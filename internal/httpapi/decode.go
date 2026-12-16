package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

// submitRequest は検証前の投入要求を表す。WorkDir が空文字なら省略（基底ディレクトリ）を表す。
type submitRequest struct {
	Type           string
	Params         map[string]string
	WorkDir        string
	IdempotencyKey *string
}

var errMalformed = errors.New("httpapi: 投入要求の形式が不正")

// decodeSubmit は投入本文を厳格に解釈する。
//
// encoding/json は構造体の項目名を大文字小文字を区別せずに照合し、重複キーを後勝ちで上書きし、
// 不正な UTF-8 を置換文字へ黙って置き換える。曖昧な入力や改変された値を受理しないよう、
// UTF-8 の妥当性とトークン走査による重複キー・後続データの検出を先に行い、各階層を map で
// 受けて項目名を完全一致させる。
//
// 契約: type（文字列）と params（文字列値のオブジェクト）は必須。workDir（空でない文字列）と
// idempotencyKey（空でなく NUL を含まない文字列）は任意。いずれも null は受け付けない。
func decodeSubmit(body []byte) (submitRequest, bool) {
	if !utf8.Valid(body) || checkJSON(body) != nil {
		return submitRequest{}, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return submitRequest{}, false
	}
	for name := range fields {
		switch name {
		case "type", "params", "workDir", "idempotencyKey":
		default:
			return submitRequest{}, false
		}
	}

	req, err := decodeFields(fields)
	if err != nil {
		return submitRequest{}, false
	}
	return req, true
}

func decodeFields(fields map[string]json.RawMessage) (submitRequest, error) {
	var req submitRequest
	rawType, ok := fields["type"]
	if !ok {
		return req, errMalformed
	}
	jobType, err := decodeString(rawType)
	if err != nil {
		return req, err
	}
	req.Type = jobType

	rawParams, ok := fields["params"]
	if !ok {
		return req, errMalformed
	}
	if req.Params, err = decodeParams(rawParams); err != nil {
		return req, err
	}

	if raw, ok := fields["workDir"]; ok {
		// 明示した空文字は相対パスの指定とみなせないため、省略と区別して拒否する。
		if req.WorkDir, err = decodeString(raw); err != nil || req.WorkDir == "" {
			return req, errMalformed
		}
	}
	if raw, ok := fields["idempotencyKey"]; ok {
		key, err := decodeString(raw)
		if err != nil || key == "" || strings.ContainsRune(key, 0) {
			return req, errMalformed
		}
		req.IdempotencyKey = &key
	}
	return req, nil
}

// decodeString は JSON 文字列だけを受け付ける（null・数値等は拒否）。
func decodeString(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", errMalformed
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", errMalformed
	}
	return s, nil
}

// decodeParams は値がすべて JSON 文字列のオブジェクトだけを受け付ける。
// 宣言との過不足・許可値・NUL の検証はジョブ定義側で行う。
func decodeParams(raw json.RawMessage) (map[string]string, error) {
	if len(raw) == 0 || raw[0] != '{' {
		return nil, errMalformed
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, errMalformed
	}
	params := make(map[string]string, len(values))
	for name, value := range values {
		s, err := decodeString(value)
		if err != nil {
			return nil, err
		}
		params[name] = s
	}
	return params, nil
}

// checkJSON は本文が単一の JSON オブジェクトで、どの階層にも同名キーがなく、
// 後続データを含まないことを確認する。
func checkJSON(body []byte) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return errMalformed
	}
	if err := walkObject(dec); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errMalformed
	}
	return nil
}

// walkObject は開き括弧を読んだ直後のオブジェクトを走査する。
func walkObject(dec *json.Decoder) error {
	seen := make(map[string]struct{})
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return errMalformed
		}
		key, ok := tok.(string)
		if !ok {
			return errMalformed
		}
		if _, dup := seen[key]; dup {
			return errMalformed
		}
		seen[key] = struct{}{}
		if err := walkValue(dec); err != nil {
			return err
		}
	}
	_, err := dec.Token()
	return err
}

func walkValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return errMalformed
	}
	switch tok {
	case json.Delim('{'):
		return walkObject(dec)
	case json.Delim('['):
		for dec.More() {
			if err := walkValue(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token()
		return err
	}
	return nil
}
