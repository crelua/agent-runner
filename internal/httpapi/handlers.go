package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/crelua/agent-runner/internal/jobdef"
	"github.com/crelua/agent-runner/internal/queue"
)

// maxBodyBytes は投入本文の上限（64 KiB）。これを超える本文は 413 とする。
const maxBodyBytes = 64 << 10

// handleSubmit は POST /jobs を処理する。新規登録はすべての検証を通過した入力に限る。
func (a *API) handleSubmit(w http.ResponseWriter, r *http.Request) {
	if !isJSONContentType(r.Header.Values("Content-Type")) {
		a.writeError(w, r, http.StatusUnsupportedMediaType, codeUnsupportedMediaType)
		return
	}
	body, status, code := readBody(w, r)
	if status != 0 {
		a.writeError(w, r, status, code)
		return
	}
	req, ok := decodeSubmit(body)
	if !ok {
		a.writeError(w, r, http.StatusBadRequest, codeInvalidRequest)
		return
	}

	submission, status, code := a.validateSubmit(req)
	switch {
	case code == codeInvalidWorkDir:
		a.matchInvalidWorkDir(w, r, req)
		return
	case status != 0:
		a.writeError(w, r, status, code)
		return
	}

	result, err := a.jobs.Enqueue(r.Context(), submission)
	var conflict *queue.IdempotencyConflict
	switch {
	case errors.As(err, &conflict):
		a.writeErrorBody(w, r, http.StatusConflict, errorBody{Code: codeIdempotencyConflict, ID: conflict.ExistingID})
	case err != nil:
		a.writeFailure(w, r, "enqueue", "", err)
	case result.Created:
		a.logJob(r.Context(), "job_submitted", result.Job)
		writeJSON(w, http.StatusCreated, newJobResponse(result.Job))
	default:
		writeJSON(w, http.StatusOK, newJobResponse(result.Job))
	}
}

// matchInvalidWorkDir は作業ディレクトリの検証に失敗した再送を既存ジョブと照合する。
func (a *API) matchInvalidWorkDir(w http.ResponseWriter, r *http.Request, req submitRequest) {
	if req.IdempotencyKey == nil || !comparableWorkDir(req.WorkDir) {
		a.writeError(w, r, http.StatusBadRequest, codeInvalidWorkDir)
		return
	}

	job, err := a.jobs.MatchSubmission(r.Context(), queue.Submission{
		Type:           req.Type,
		Params:         req.Params,
		WorkDir:        filepath.Clean(req.WorkDir),
		IdempotencyKey: req.IdempotencyKey,
	})
	var conflict *queue.IdempotencyConflict
	switch {
	case errors.Is(err, queue.ErrNotFound):
		a.writeError(w, r, http.StatusBadRequest, codeInvalidWorkDir)
	case errors.As(err, &conflict):
		a.writeErrorBody(w, r, http.StatusConflict, errorBody{Code: codeIdempotencyConflict, ID: conflict.ExistingID})
	case err != nil:
		a.writeFailure(w, r, "match_submission", "", err)
	default:
		writeJSON(w, http.StatusOK, newJobResponse(job))
	}
}

// comparableWorkDir は、ディレクトリの実体を解決せずに比較できる表記かを判定する。
// .. の意味はリンク先によって変わるため、正規化する前に要素として検出する。
func comparableWorkDir(workDir string) bool {
	if filepath.IsAbs(workDir) || strings.ContainsRune(workDir, 0) {
		return false
	}
	for element := range strings.SplitSeq(filepath.ToSlash(workDir), "/") {
		if element == ".." {
			return false
		}
	}
	return true
}

// validateSubmit は種別・パラメータ・作業ディレクトリを定義で検証し、キューへ渡す入力を作る。
// 作業ディレクトリは基底からの正規化済み相対パス、ダイジェストは受付時の定義の値を渡す。
func (a *API) validateSubmit(req submitRequest) (queue.Submission, int, string) {
	def, ok := a.defs.Lookup(req.Type)
	if !ok {
		return queue.Submission{}, http.StatusBadRequest, codeUnknownType
	}
	inv, err := def.Prepare(req.Params, req.WorkDir)
	switch {
	case errors.Is(err, jobdef.ErrInvalidParams):
		return queue.Submission{}, http.StatusBadRequest, codeInvalidParams
	case errors.Is(err, jobdef.ErrInvalidWorkDir):
		return queue.Submission{}, http.StatusBadRequest, codeInvalidWorkDir
	case errors.Is(err, jobdef.ErrDefinitionUnavailable):
		// 読込後に固定実行ファイル・基底ディレクトリの実体が定義と一致しなくなった状態で、
		// 要求の内容では解消できない運用側の障害として扱う。
		a.logger.Warn("job_definition_unavailable",
			slog.String("event", "job_definition_unavailable"),
			slog.String("operation", "validate_submit"),
			slog.String("type", def.Type()),
			slog.String("cause", jobdef.ErrDefinitionUnavailable.Error()))
		return queue.Submission{}, http.StatusInternalServerError, codeDefinitionUnavailable
	case err != nil:
		a.logger.Warn("http_dependency_failed",
			slog.String("event", "http_dependency_failed"),
			slog.String("operation", "validate_submit"),
			slog.String("cause", "unexpected job definition validation error"))
		return queue.Submission{}, http.StatusInternalServerError, codeInternal
	}
	return queue.Submission{
		Type:             def.Type(),
		Params:           req.Params,
		WorkDir:          inv.WorkDir,
		DefinitionDigest: inv.Digest,
		IdempotencyKey:   req.IdempotencyKey,
	}, 0, ""
}

// handleGet は GET /jobs/{id} を処理する。
func (a *API) handleGet(w http.ResponseWriter, r *http.Request, id string) {
	job, err := a.jobs.Get(r.Context(), id)
	if err != nil {
		a.writeFailure(w, r, "get", id, err)
		return
	}
	writeJSON(w, http.StatusOK, newJobResponse(job))
}

// handleCancel は POST /jobs/{id}/cancel を処理する。本文は空に限る。取消はワーカーの操作
// 1回に委譲し、待機取消・実行中受理・既終端・不明 id・一時失敗を 200/202/200/404/503 へ写像する。
func (a *API) handleCancel(w http.ResponseWriter, r *http.Request, id string) {
	if !isEmptyBody(r) {
		a.writeError(w, r, http.StatusBadRequest, codeInvalidRequest)
		return
	}

	job, disposition, err := a.canceler.Cancel(r.Context(), id)
	if err != nil {
		a.writeFailure(w, r, "cancel", id, err)
		return
	}
	switch disposition {
	case queue.CanceledQueued, queue.AlreadyTerminal:
		a.logJob(r.Context(), "job_cancel", job)
		writeJSON(w, http.StatusOK, newJobResponse(job))
	case queue.CancelRequested:
		a.logJob(r.Context(), "job_cancel", job)
		writeJSON(w, http.StatusAccepted, newJobResponse(job))
	default:
		a.logDependencyFailure(r.Context(), "cancel", id, "unexpected cancel disposition")
		a.writeError(w, r, http.StatusInternalServerError, codeInternal)
	}
}

// writeFailure は依存先のエラーを公開状態へ写像する。不明 id は 404、停止中・DB の一時失敗・
// コミット未確認・要求の中断は 503、それ以外は 500 とし、応答には生のエラーを出さない。
// 500 と DB の一時失敗・コミット未確認の 503 では、安全な原因文だけを 1 回だけログへ記録する。
func (a *API) writeFailure(w http.ResponseWriter, r *http.Request, operation, jobID string, err error) {
	switch {
	case operation != "enqueue" && errors.Is(err, queue.ErrNotFound):
		a.writeError(w, r, http.StatusNotFound, codeNotFound)
	case isTemporary(err):
		if shouldLogTemporaryCause(err) {
			a.logDependencyFailure(r.Context(), operation, jobID, err.Error())
		}
		a.writeError(w, r, http.StatusServiceUnavailable, codeUnavailable)
	default:
		a.logDependencyFailure(r.Context(), operation, jobID, err.Error())
		a.writeError(w, r, http.StatusInternalServerError, codeInternal)
	}
}

func isTemporary(err error) bool {
	return errors.Is(err, ErrUnavailable) ||
		errors.Is(err, queue.ErrBusy) ||
		errors.Is(err, queue.ErrCommit) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

func shouldLogTemporaryCause(err error) bool {
	return errors.Is(err, queue.ErrBusy) || errors.Is(err, queue.ErrCommit)
}

func (a *API) logDependencyFailure(ctx context.Context, operation, jobID, cause string) {
	attrs := make([]slog.Attr, 0, 4)
	attrs = append(attrs,
		slog.String("event", "http_dependency_failed"),
		slog.String("operation", operation),
		slog.String("cause", cause),
	)
	if isCanonicalJobID(jobID) {
		attrs = append(attrs, slog.String("job_id", jobID))
	}
	a.logger.LogAttrs(ctx, slog.LevelWarn, "http_dependency_failed", attrs...)
}

// isCanonicalJobID は id が正の int64 の正規の十進表記かを返す。
func isCanonicalJobID(id string) bool {
	n, err := strconv.ParseInt(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == id
}

func (a *API) logJob(ctx context.Context, event string, job queue.Job) {
	a.logger.LogAttrs(ctx, slog.LevelInfo, event,
		slog.String("event", event),
		slog.String("job_id", job.ID),
		slog.String("state", string(job.State)),
	)
}

// isJSONContentType は Content-Type が単一の application/json（charset は utf-8 のみ可）かを返す。
func isJSONContentType(values []string) bool {
	if len(values) != 1 {
		return false
	}
	mediaType, params, err := mime.ParseMediaType(values[0])
	if err != nil || mediaType != "application/json" {
		return false
	}
	for name, value := range params {
		if name != "charset" || !strings.EqualFold(value, "utf-8") {
			return false
		}
	}
	return true
}

// readBody は投入本文を上限付きで読み取る。失敗時は HTTP 状態とエラーコードを返す。
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, int, string) {
	if r.ContentLength > maxBodyBytes {
		return nil, http.StatusRequestEntityTooLarge, codePayloadTooLarge
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, http.StatusRequestEntityTooLarge, codePayloadTooLarge
	case err != nil:
		return nil, http.StatusBadRequest, codeInvalidRequest
	}
	return body, 0, ""
}

// isEmptyBody は本文が空であることを確認する。長さ不明の本文は1バイトだけ読んで判定する。
func isEmptyBody(r *http.Request) bool {
	if r.ContentLength > 0 {
		return false
	}
	n, err := io.ReadFull(r.Body, make([]byte, 1))
	return n == 0 && errors.Is(err, io.EOF)
}
