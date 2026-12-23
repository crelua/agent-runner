package jobdef

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
)

// 定義ファイルの項目名。encoding/json の構造体デコードは項目名を大文字小文字を区別せず照合し、
// 重複キーは後勝ちで黙って上書きするため、項目名は map 経由で完全一致させる。
const (
	fieldExecutable     = "executable"
	fieldBaseDir        = "baseDir"
	fieldArgs           = "args"
	fieldStdinTemplate  = "stdinTemplate"
	fieldParameters     = "parameters"
	fieldEnvAllow       = "envAllow"
	fieldEnvRedact      = "envRedact"
	fieldTimeoutSeconds = "timeoutSeconds"
)

var requiredFields = []string{
	fieldExecutable, fieldBaseDir, fieldArgs, fieldParameters, fieldEnvAllow, fieldTimeoutSeconds,
}

var errNull = errors.New("null は指定できない")

// rawJob は型だけを確認したジョブ定義。意味の検証は buildDefinition で行う。
type rawJob struct {
	executable    string
	baseDir       string
	args          []string
	stdinTemplate *string
	// parameters の値が nil の場合は自由文字列、非 nil の場合は許可値の列挙を表す。
	parameters     map[string][]string
	envAllow       []string
	envRedact      []string
	timeoutSeconds int
}

func fileError(reason string) error {
	return fmt.Errorf("%w: %s", ErrInvalidDefinition, reason)
}

func fieldError(jobType, field, reason string) error {
	return fmt.Errorf("%w: 種別 %q の %s: %s", ErrInvalidDefinition, jobType, field, reason)
}

// decodeFile は定義ファイルを {jobs:{種別:定義}} として厳格に解釈する。
func decodeFile(data []byte) (map[string]rawJob, error) {
	if err := checkJSON(data); err != nil {
		return nil, fileError("JSON の形式が不正、または重複したキーがある")
	}

	var top map[string]json.RawMessage
	if err := decodeNonNull(data, &top); err != nil {
		return nil, fileError("最上位がオブジェクトでない")
	}
	if len(top) != 1 || top["jobs"] == nil {
		return nil, fileError("最上位は jobs だけを持つ必要がある")
	}
	var jobs map[string]json.RawMessage
	if err := decodeNonNull(top["jobs"], &jobs); err != nil {
		return nil, fileError("jobs がオブジェクトでない")
	}
	if len(jobs) == 0 {
		return nil, fileError("jobs に定義がない")
	}

	raws := make(map[string]rawJob, len(jobs))
	for _, jobType := range sortedKeys(jobs) {
		if jobType == "" {
			return nil, fileError("空の種別名は指定できない")
		}
		raw, err := decodeJob(jobType, jobs[jobType])
		if err != nil {
			return nil, err
		}
		raws[jobType] = raw
	}
	return raws, nil
}

func decodeJob(jobType string, data json.RawMessage) (rawJob, error) {
	var fields map[string]json.RawMessage
	if err := decodeNonNull(data, &fields); err != nil {
		return rawJob{}, fieldError(jobType, "定義", "オブジェクトでない")
	}
	for name := range fields {
		if name != fieldStdinTemplate && name != fieldEnvRedact && !slices.Contains(requiredFields, name) {
			return rawJob{}, fieldError(jobType, "定義", "未知の項目がある")
		}
	}
	for _, name := range requiredFields {
		if _, ok := fields[name]; !ok {
			return rawJob{}, fieldError(jobType, name, "必須項目がない")
		}
	}

	var raw rawJob
	decoders := []struct {
		name   string
		decode func(json.RawMessage) error
	}{
		{fieldExecutable, func(m json.RawMessage) error { return decodeNonNull(m, &raw.executable) }},
		{fieldBaseDir, func(m json.RawMessage) error { return decodeNonNull(m, &raw.baseDir) }},
		{fieldArgs, func(m json.RawMessage) (err error) { raw.args, err = decodeStrings(m); return err }},
		{fieldParameters, func(m json.RawMessage) (err error) { raw.parameters, err = decodeParameters(m); return err }},
		{fieldEnvAllow, func(m json.RawMessage) (err error) { raw.envAllow, err = decodeStrings(m); return err }},
		{fieldTimeoutSeconds, func(m json.RawMessage) error { return decodeNonNull(m, &raw.timeoutSeconds) }},
	}
	for _, d := range decoders {
		if err := d.decode(fields[d.name]); err != nil {
			return rawJob{}, fieldError(jobType, d.name, "型が不正")
		}
	}
	if m, ok := fields[fieldStdinTemplate]; ok {
		raw.stdinTemplate = new(string)
		if err := decodeNonNull(m, raw.stdinTemplate); err != nil {
			return rawJob{}, fieldError(jobType, fieldStdinTemplate, "型が不正")
		}
	}
	if m, ok := fields[fieldEnvRedact]; ok {
		names, err := decodeStrings(m)
		if err != nil {
			return rawJob{}, fieldError(jobType, fieldEnvRedact, "型が不正")
		}
		raw.envRedact = names
	}
	return raw, nil
}

// decodeParameters は名前→許可値配列または null を解釈する。
func decodeParameters(data json.RawMessage) (map[string][]string, error) {
	var fields map[string]json.RawMessage
	if err := decodeNonNull(data, &fields); err != nil {
		return nil, err
	}

	params := make(map[string][]string, len(fields))
	for name, m := range fields {
		if isNull(m) {
			params[name] = nil
			continue
		}
		values, err := decodeStrings(m)
		if err != nil {
			return nil, err
		}
		params[name] = values
	}
	return params, nil
}

// decodeStrings は null 要素を含まない文字列配列を解釈する。空配列は非 nil で返す。
func decodeStrings(data json.RawMessage) ([]string, error) {
	var ptrs []*string
	if err := decodeNonNull(data, &ptrs); err != nil {
		return nil, err
	}

	values := make([]string, len(ptrs))
	for i, p := range ptrs {
		if p == nil {
			return nil, errNull
		}
		values[i] = *p
	}
	return values, nil
}

// decodeNonNull は null を拒否して値を解釈する。encoding/json は null を無視して
// ゼロ値を残すため、必須項目の欠落を検出できるよう明示的に拒否する。
func decodeNonNull(data []byte, v any) error {
	if isNull(data) {
		return errNull
	}
	return json.Unmarshal(data, v)
}

func isNull(data []byte) bool {
	return bytes.Equal(bytes.TrimSpace(data), []byte("null"))
}

// checkJSON は単一の JSON 値であり、どのオブジェクトにも完全一致で重複するキーがないことを確認する。
func checkJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := walkValue(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("JSON 値の後に余分なデータがある")
	}
	return nil
}

func walkValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}

	switch delim {
	case '{':
		if err := walkObject(dec); err != nil {
			return err
		}
	case '[':
		for dec.More() {
			if err := walkValue(dec); err != nil {
				return err
			}
		}
	}
	// 対応する閉じ区切りを読み進める。
	_, err = dec.Token()
	return err
}

func walkObject(dec *json.Decoder) error {
	seen := make(map[string]struct{})
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return errors.New("オブジェクトのキーが文字列でない")
		}
		if _, dup := seen[key]; dup {
			return errors.New("重複したキーがある")
		}
		seen[key] = struct{}{}
		if err := walkValue(dec); err != nil {
			return err
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
