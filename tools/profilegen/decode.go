package profilegen

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

func decodeConfig(data []byte) (*Config, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("プロファイル設定は UTF-8 が必要")
	}
	var file json.RawMessage
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, errors.New("プロファイル設定の JSON が不正")
	}
	var config Config
	if err := decodeFields(file, map[string]any{
		"version":  &config.Version,
		"agents":   &idMap[Agent]{&config.Agents},
		"profiles": &idMap[Profile]{&config.Profiles},
		"routes":   &idMap[Route]{&config.Routes},
	}, nil); err != nil {
		return nil, err
	}
	if err := config.validate(); err != nil {
		return nil, err
	}
	return &config, nil
}

// UnmarshalJSON はCLI の工程マップを厳格に読み込む。
func (a *Agent) UnmarshalJSON(data []byte) error {
	return decodeFields(data, map[string]any{"stages": &idMap[Stage]{&a.Stages}}, nil)
}

// UnmarshalJSON は工程の実行定義を厳格に読み込む。
func (s *Stage) UnmarshalJSON(data []byte) error {
	return decodeFields(data, map[string]any{
		"executable": &s.Executable, "baseDir": &s.BaseDir,
		"argsBefore": &fixedStrings{&s.ArgsBefore}, "argsAfter": &fixedStrings{&s.ArgsAfter},
		"envAllow": &fixedStrings{&s.EnvAllow}, "timeoutSeconds": &s.TimeoutSeconds, "stdinTemplate": &s.StdinTemplate,
	}, map[string]any{
		"envRedact": &fixedStrings{&s.EnvRedact},
	})
}

// UnmarshalJSON はCLI の参照と固定 argv 片を厳格に読み込む。
func (p *Profile) UnmarshalJSON(data []byte) error {
	return decodeFields(data, map[string]any{"agent": &p.Agent, "args": &fixedStrings{&p.Args}}, nil)
}

// UnmarshalJSON は工程の許可と旧名を厳格に読み込む。
func (r *Route) UnmarshalJSON(data []byte) error {
	return decodeFields(data, map[string]any{"default": &r.Default, "allow": &idMap[string]{&r.Allow}},
		map[string]any{"legacy": &idMap[string]{&r.Legacy}})
}

type configError struct {
	path   string
	reason string
}

func (e *configError) Error() string {
	if e.path == "" {
		return e.reason
	}
	return e.path + ": " + e.reason
}

func configErrorAt(path, reason string) error {
	return &configError{path: path, reason: reason}
}

// decodeFields はフィールド名を完全一致させ、必須項目と型を検査する。
func decodeFields(data []byte, required, optional map[string]any) error {
	fields, err := readObject(data)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		target := required[name]
		if target == nil {
			target = optional[name]
		}
		if target == nil {
			return configErrorAt("", "未知のフィールドがある")
		}
		if err := decodeValue(name, fields[name], target); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(required)) {
		if fields[name] == nil {
			return configErrorAt(name, "必須フィールドがない")
		}
	}
	return nil
}

// readObject は単一オブジェクトを読み取る。キーのエスケープ解釈後に重複を検査する。
func readObject(data []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	open, err := dec.Token()
	if err != nil || open != json.Delim('{') {
		return nil, configErrorAt("", "オブジェクトが必要")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, configErrorAt("", "オブジェクトのキーが不正")
		}
		if _, exists := fields[key]; exists {
			return nil, configErrorAt("", "重複したキーがある")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, configErrorAt("", "オブジェクトの値が不正")
		}
		fields[key] = value
	}
	// 呼び出し元の json.Unmarshal が閉じ区切りと末尾まで検証済み。
	return fields, nil
}

func decodeValue(name string, data []byte, target any) error {
	if bytes.Equal(data, []byte("null")) {
		return configErrorAt(name, "null は指定できない")
	}
	if err := json.Unmarshal(data, target); err != nil {
		var fieldErr *configError
		if errors.As(err, &fieldErr) {
			path := name
			if fieldErr.path != "" {
				path += "." + fieldErr.path
			}
			return configErrorAt(path, fieldErr.reason)
		}
		return configErrorAt(name, "値の型が不正")
	}
	return nil
}

// idMap は識別子をキーとするオブジェクトを検証して、型付きマップに読み込む。
type idMap[V any] struct {
	values *map[string]V
}

func (m idMap[V]) UnmarshalJSON(data []byte) error {
	fields, err := readObject(data)
	if err != nil {
		return err
	}
	values := make(map[string]V, len(fields))
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if !identifierPattern.MatchString(name) {
			return configErrorAt("", "不正な識別子のキーがある")
		}
		var value V
		if err := decodeValue(name, fields[name], &value); err != nil {
			return err
		}
		values[name] = value
	}
	*m.values = values
	return nil
}

// fixedStrings は JSON の null 要素を空文字列として受理しない。
type fixedStrings struct {
	values *[]string
}

func (s fixedStrings) UnmarshalJSON(data []byte) error {
	var elements []*string
	if err := json.Unmarshal(data, &elements); err != nil {
		return configErrorAt("", "文字列配列が必要")
	}
	values := make([]string, len(elements))
	for i, element := range elements {
		if element == nil || strings.ContainsRune(*element, 0) {
			return configErrorAt("", fmt.Sprintf("配列の要素 %d は null または NUL を含む", i))
		}
		values[i] = *element
	}
	*s.values = values
	return nil
}
