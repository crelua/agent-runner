package resultv1

import (
	"bytes"
	"encoding/json"
	"errors"
	"unicode/utf8"
)

func decodeResult(data []byte, claude bool) (Result, error) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return Result{}, errors.New("結果は単一の UTF-8 JSON 値が必要")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := rejectDuplicates(dec); err != nil {
		return Result{}, errors.New("結果 JSON に重複キーがある")
	}

	if claude {
		var err error
		data, err = unwrapClaude(data)
		if err != nil {
			return Result{}, err
		}
	}

	var r Result
	err := decodeObject(data, map[string]any{
		"version": &r.Version, "stage": &r.Stage, "targetSha": &r.TargetSHA, "runId": &r.RunID,
		"technicalVerdict": &r.TechnicalVerdict, "report": &r.Report,
		"unperformedChecks": &r.UnperformedChecks, "findings": &r.Findings,
		"resolvedFindingIds": &r.ResolvedFindingIDs, "changeSummary": &r.ChangeSummary,
		"commitMessage": &r.CommitMessage,
	}, "")
	return r, err
}

func unwrapClaude(data []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, errors.New("外包には Claude の JSON オブジェクトが必要")
	}
	var typ, subtype string
	var failed *bool
	if json.Unmarshal(fields["type"], &typ) != nil || typ != "result" ||
		json.Unmarshal(fields["subtype"], &subtype) != nil || subtype != "success" ||
		json.Unmarshal(fields["is_error"], &failed) != nil || failed == nil || *failed {
		return nil, errors.New("外包が Claude の成功を示していない")
	}
	return fields["structured_output"], nil
}

// UnmarshalJSON は未実施検証の必須項目と型を検査する。
func (c *UnperformedCheck) UnmarshalJSON(data []byte) error {
	return decodeObject(data, map[string]any{"checkId": &c.ID, "content": &c.Content, "reason": &c.Reason}, "")
}

// UnmarshalJSON は指摘の必須項目と型を検査し、location の明示的な null を許容する。
func (f *Finding) UnmarshalJSON(data []byte) error {
	return decodeObject(data, map[string]any{
		"id": &f.ID, "content": &f.Content, "severity": &f.Severity, "origin": &f.Origin, "location": &f.Location,
	}, "location")
}

// decodeObject は項目名を完全一致させる。重複は受領入口で先に検査する。
func decodeObject(data []byte, required map[string]any, nullable string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || len(fields) != len(required) {
		return errors.New("結果のオブジェクト項目が過不足または不正")
	}
	for key, target := range required {
		raw, exists := fields[key]
		if !exists || (key != nullable && bytes.Equal(raw, []byte("null"))) || json.Unmarshal(raw, target) != nil {
			// 項目名は実装側で定義したキーに限り、生の JSON やデコードエラーは返さない。
			return errors.New("結果の必須項目が欠落または不正: " + key)
		}
	}
	return nil
}

// rejectDuplicates は v1 デコーダの後勝ちによる上書きを防ぐ。JSON の構文と深さは json.Valid で検査済み。
func rejectDuplicates(dec *json.Decoder) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		if err := scanMembers(dec); err != nil {
			return err
		}
	case json.Delim('['):
		for dec.More() {
			if err := rejectDuplicates(dec); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token()
	return err
}

func scanMembers(dec *json.Decoder) error {
	seen := make(map[string]struct{})
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		name, ok := key.(string)
		if !ok {
			return errors.New("オブジェクトのキーが不正")
		}
		if _, exists := seen[name]; exists {
			return errors.New("オブジェクトのキーが重複")
		}
		seen[name] = struct{}{}
		if err := rejectDuplicates(dec); err != nil {
			return err
		}
	}
	return nil
}
