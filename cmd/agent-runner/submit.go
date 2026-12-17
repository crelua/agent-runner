package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crelua/agent-runner/internal/config"
)

const (
	submitUsage    = "usage: agent-runner submit --type TYPE --idempotency-key KEY [--work-dir REL] [--param NAME=VALUE ...]"
	submitMaxBytes = 64 << 10
	submitTimeout  = 5 * time.Second
)

type submitPayload struct {
	Type           string            `json:"type"`
	Params         map[string]string `json:"params"`
	IdempotencyKey string            `json:"idempotencyKey"`
	WorkDir        string            `json:"workDir,omitempty"`
}

func runSubmit(args []string, stdout, stderr io.Writer) int {
	payload, ok := parseSubmitArgs(args)
	if !ok {
		return submitFailure(stderr, exitUsage, submitUsage)
	}
	addr, token, err := config.LoadSubmitTarget()
	if err != nil {
		return submitFailure(stderr, exitUsage, "invalid_config")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return submitFailure(stderr, exitFailure, "request_encoding_failed")
	}
	if len(body) > submitMaxBytes {
		return submitFailure(stderr, exitUsage, "request_too_large")
	}

	receipt, failure := postSubmission(addr, token, body)
	if failure != "" {
		return submitFailure(stderr, exitFailure, failure)
	}
	if err := json.NewEncoder(stdout).Encode(receipt); err != nil {
		return submitFailure(stderr, exitFailure, "output_failed")
	}
	return exitOK
}

func submitFailure(stderr io.Writer, code int, message string) int {
	_, _ = fmt.Fprintln(stderr, message)
	return code
}

func parseSubmitArgs(args []string) (submitPayload, bool) {
	payload := submitPayload{Params: make(map[string]string)}
	if len(args)%2 != 0 {
		return submitPayload{}, false
	}
	single := map[string]*string{
		"--type": &payload.Type, "--idempotency-key": &payload.IdempotencyKey, "--work-dir": &payload.WorkDir,
	}
	for i := 0; i < len(args); i += 2 {
		option, value := args[i], args[i+1]
		if !utf8.ValidString(value) {
			return submitPayload{}, false
		}
		if option == "--param" {
			if !addSubmitParam(payload.Params, value) {
				return submitPayload{}, false
			}
			continue
		}
		dest, known := single[option]
		if !known || *dest != "" || value == "" {
			return submitPayload{}, false
		}
		*dest = value
	}
	return payload, payload.Type != "" && payload.IdempotencyKey != ""
}

func addSubmitParam(params map[string]string, arg string) bool {
	name, value, found := strings.Cut(arg, "=")
	if !found || name == "" {
		return false
	}
	if _, duplicate := params[name]; duplicate {
		return false
	}
	params[name] = value
	return true
}

func postSubmission(addr, token string, body []byte) (submitReceipt, string) {
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/jobs", bytes.NewReader(body))
	if err != nil {
		return submitReceipt{}, "request_setup_failed"
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	// 新規接続だけを使い、再利用接続上の透過的な再送と環境プロキシを使わない。
	client := &http.Client{
		Transport: &http.Transport{
			DisableKeepAlives:      true,
			DisableCompression:     true,
			MaxResponseHeaderBytes: submitMaxBytes,
		},
		Timeout:       submitTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return submitReceipt{}, "submission_unknown"
	}
	defer func() { _ = resp.Body.Close() }()

	if failure := submitStatusFailure(resp.StatusCode); failure != "" {
		return submitReceipt{}, failure
	}
	return readSubmitReceipt(resp.Body)
}

func submitStatusFailure(status int) string {
	switch status {
	case http.StatusCreated, http.StatusOK:
		return ""
	case http.StatusConflict:
		return "idempotency_conflict"
	case http.StatusBadRequest:
		return "invalid_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusServiceUnavailable:
		return "unavailable"
	default:
		return "unexpected_status"
	}
}

func readSubmitReceipt(body io.Reader) (submitReceipt, string) {
	data, err := io.ReadAll(io.LimitReader(body, submitMaxBytes+1))
	if errors.Is(err, context.DeadlineExceeded) {
		return submitReceipt{}, "submission_unknown"
	}
	if err != nil || len(data) > submitMaxBytes {
		return submitReceipt{}, "invalid_response"
	}
	receipt, ok := decodeSubmitReceipt(data)
	if !ok {
		return submitReceipt{}, "invalid_response"
	}
	return receipt, ""
}
