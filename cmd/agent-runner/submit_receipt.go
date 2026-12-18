package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

type submitReceipt struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

func decodeSubmitReceipt(data []byte) (submitReceipt, bool) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return submitReceipt{}, false
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return submitReceipt{}, false
	}

	fields := make(map[string]string, 2)
	for decoder.More() {
		if !readReceiptField(decoder, fields) {
			return submitReceipt{}, false
		}
	}
	receipt := submitReceipt{ID: fields["id"], State: fields["state"]}
	return receipt, positiveDecimal(receipt.ID) && knownSubmitState(receipt.State)
}

// readReceiptField は必須項目の重複や大文字小文字だけが異なる別名を拒否する。
func readReceiptField(decoder *json.Decoder, fields map[string]string) bool {
	token, err := decoder.Token()
	key, ok := token.(string)
	if err != nil || !ok {
		return false
	}
	switch {
	case key == "id" || key == "state":
		if _, exists := fields[key]; exists {
			return false
		}
		var value string
		if err := decoder.Decode(&value); err != nil {
			return false
		}
		fields[key] = value
		return true
	case strings.EqualFold(key, "id") || strings.EqualFold(key, "state"):
		return false
	default:
		var ignored json.RawMessage
		return decoder.Decode(&ignored) == nil
	}
}

func positiveDecimal(id string) bool {
	for _, digit := range id {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return strings.TrimLeft(id, "0") != ""
}

func knownSubmitState(state string) bool {
	switch state {
	case "queued", "running", "succeeded", "failed", "canceled":
		return true
	default:
		return false
	}
}
