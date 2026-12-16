package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/crelua/agent-runner/internal/queue"
)

// 対外エラーコード。{"error":{"code":...}} の code に使う。
const (
	codeInvalidRequest        = "invalid_request"
	codeUnknownType           = "unknown_type"
	codeInvalidParams         = "invalid_params"
	codeInvalidWorkDir        = "invalid_workdir"
	codeUnauthorized          = "unauthorized"
	codeForbidden             = "forbidden"
	codeNotFound              = "not_found"
	codeMethodNotAllowed      = "method_not_allowed"
	codeIdempotencyConflict   = "idempotency_conflict"
	codePayloadTooLarge       = "payload_too_large"
	codeUnsupportedMediaType  = "unsupported_media_type"
	codeUnavailable           = "unavailable"
	codeDefinitionUnavailable = "definition_unavailable"
	codeInternal              = "internal"
)

type healthResponse struct {
	Status string `json:"status"`
}

type errorBody struct {
	Code string `json:"code"`
	// ID は冪等衝突のときだけ既存ジョブの id を併記する。
	ID string `json:"id,omitempty"`
}

type errorResponse struct {
	Error errorBody `json:"error"`
}

// jobResponse は公開するジョブ表現。入力（params・workDir・冪等キー）と定義ダイジェストは含めない。
// 未確定の値は null で表す。
type jobResponse struct {
	ID              string  `json:"id"`
	Type            string  `json:"type"`
	State           string  `json:"state"`
	CreatedAt       string  `json:"createdAt"`
	StartedAt       *string `json:"startedAt"`
	FinishedAt      *string `json:"finishedAt"`
	ExitCode        *int    `json:"exitCode"`
	ErrorCode       *string `json:"errorCode"`
	LogRef          *string `json:"logRef"`
	Truncated       bool    `json:"truncated"`
	CancelRequested bool    `json:"cancelRequested"`
}

func newJobResponse(job queue.Job) jobResponse {
	return jobResponse{
		ID:         job.ID,
		Type:       job.Type,
		State:      string(job.State),
		CreatedAt:  formatTime(job.CreatedAt),
		StartedAt:  formatOptionalTime(job.StartedAt),
		FinishedAt: formatOptionalTime(job.FinishedAt),
		ExitCode:   job.ExitCode,
		ErrorCode:  job.ErrorCode,
		LogRef:     job.LogRef,
		Truncated:  job.Truncated,
		// 取消要求は実行中のジョブに限り true とする（D06）。
		CancelRequested: job.CancelRequested && job.State == queue.Running,
	}
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func formatOptionalTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := formatTime(*t)
	return &s
}

// writeJSON は JSON 応答を書き込む。CORS の許可ヘッダは付与しない。
func writeJSON(w http.ResponseWriter, status int, body any) {
	data, err := json.Marshal(body)
	if err != nil {
		// 応答型はすべて固定の構造体で、符号化に失敗しない。
		status = http.StatusInternalServerError
		data = []byte(`{"error":{"code":"internal"}}`)
	}
	header := w.Header()
	header.Set("Content-Type", "application/json")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
}

// writeError はエラー応答を書き込み、拒否・失敗を安全な項目だけで記録する。
// 入力値・ヘッダ値・生のエラーはログにも含めない。
func (a *API) writeError(w http.ResponseWriter, r *http.Request, status int, code string) {
	a.writeErrorBody(w, r, status, errorBody{Code: code})
}

func (a *API) writeErrorBody(w http.ResponseWriter, r *http.Request, status int, body errorBody) {
	level := slog.LevelInfo
	if status >= http.StatusInternalServerError {
		level = slog.LevelWarn
	}
	a.logger.LogAttrs(r.Context(), level, "http_request_rejected",
		slog.String("event", "http_request_rejected"),
		slog.Int("status", status),
		slog.String("code", body.Code),
	)
	writeJSON(w, status, errorResponse{Error: body})
}
