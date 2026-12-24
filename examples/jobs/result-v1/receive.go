// Package resultv1 は固定枠から工程結果を受領する呼出元向けの例を提供する。
package resultv1

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const maxResultBytes = 1 << 20

// Assignment は読み取り専用の assignment.json の内容を表す。
type Assignment struct {
	ReservationID string         `json:"reservationId"`
	JobType       string         `json:"jobType"`
	IssueNumber   string         `json:"issueNumber"`
	WorkDir       string         `json:"workDir"`
	TargetSHA     string         `json:"targetSha"`
	PreparedScope string         `json:"preparedScope"`
	Checks        []Check        `json:"checks"`
	PriorFindings []PriorFinding `json:"priorFindings"`
}

// Check は割当済みの検証と、その担当 job または caller を表す。
type Check struct {
	ID      string `json:"checkId"`
	Content string `json:"content"`
	Owner   string `json:"owner"`
}

// PriorFinding は前回受領した指摘を表す。
type PriorFinding struct {
	ID       string  `json:"id"`
	Content  string  `json:"content"`
	Severity string  `json:"severity"`
	Location *string `json:"location"`
}

// Reservation は呼出元が保持する元の割当と、投入時に独立確認した情報を表す。
type Reservation struct {
	Assignment      Assignment
	IdempotencyKey  string
	ObservedHEAD    string
	WorktreeChanged *bool // 実装時に呼出元が結果と独立に確認した差分の有無。
	Canceled        bool  // 呼出元の取消記録。
}

// Submission は投入記録と同じ受付の jobId との対応を表す。
type Submission struct {
	ReservationID  string
	JobType        string
	WorkDir        string
	IdempotencyKey string
	JobID          string
}

// JobStatus は GET /jobs/{id} から使う項目を表す。
type JobStatus struct {
	ID              string `json:"id"`
	Type            string `json:"type"`
	State           string `json:"state"`
	ExitCode        *int   `json:"exitCode"`
	CancelRequested bool   `json:"cancelRequested"`
}

// Snapshot は呼出元が管理する結果枠の記録。Dir は停止後に書き手から隔離したディレクトリ。
type Snapshot struct {
	Dir           string
	ReservationID string
	PreparedEmpty bool
	Sealed        bool
}

// Accepted は検証済みの結果と呼出元が付加した項目を表す。
type Accepted struct {
	Result
	JobID              string `json:"jobId"`
	RegistrationStatus string `json:"registrationStatus"`
}

// Receive は信頼済みの呼出元記録、終端、固定した結果の順で照合する。
// 枠の排他・準備・固定・退避、登録と読戻しは呼出元の責務。
func Receive(reservation Reservation, submission Submission, status JobStatus, snapshot Snapshot) (*Accepted, error) {
	stage, claude, err := verifyExecution(reservation, submission, status)
	if err != nil {
		return nil, err
	}
	if snapshot.ReservationID != reservation.Assignment.ReservationID ||
		!snapshot.PreparedEmpty || !snapshot.Sealed || !filepath.IsAbs(snapshot.Dir) {
		return nil, errors.New("当該予約の結果枠を確認できない")
	}

	data, err := readResult(snapshot.Dir)
	if err != nil {
		return nil, err
	}
	result, err := decodeResult(data, claude)
	if err != nil {
		return nil, err
	}
	if err := result.validate(reservation, stage); err != nil {
		return nil, err
	}

	return &Accepted{Result: result, JobID: submission.JobID, RegistrationStatus: "pending"}, nil
}

func verifyExecution(r Reservation, s Submission, status JobStatus) (stage string, claude bool, err error) {
	a := r.Assignment
	if a.ReservationID == "" || a.WorkDir == "" || a.IssueNumber == "" || a.PreparedScope == "" ||
		!shaPattern.MatchString(a.TargetSHA) || r.ObservedHEAD != a.TargetSHA {
		return "", false, errors.New("割当または独立確認した HEAD が不正")
	}
	switch a.JobType {
	case "codex-sub-implementation", "claude-sub-implementation":
		stage = "implementation"
	case "codex-sub-code-review", "claude-sub-code-review":
		stage = "code-review"
	default:
		return "", false, errors.New("割当の jobType が対象外")
	}
	if r.IdempotencyKey == "" || s.JobID == "" ||
		s.IdempotencyKey != r.IdempotencyKey || s.ReservationID != a.ReservationID ||
		s.JobType != a.JobType || s.WorkDir != a.WorkDir {
		return "", false, errors.New("当該予約の投入と受付を照合できない")
	}
	if status.ID != s.JobID || status.Type != a.JobType || status.State != "succeeded" ||
		status.ExitCode == nil || *status.ExitCode != 0 || r.Canceled || status.CancelRequested {
		return "", false, errors.New("当該受付の成功終端を確認できない")
	}
	claude = a.JobType == "claude-sub-"+stage
	return stage, claude, nil
}

func readResult(dir string) ([]byte, error) {
	dir = filepath.Clean(dir)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, errors.New("結果枠が実ディレクトリではない")
	}
	name := filepath.Join(dir, "result.json")
	before, err := os.Lstat(name)
	if err != nil || !singleLinkFile(before) {
		return nil, errors.New("結果が単一リンクの通常ファイルではない")
	}

	// 呼出元が残留書き手を確認し、保護領域へディレクトリごと固定した後に開く。
	file, err := os.Open(name)
	if err != nil {
		return nil, errors.New("結果ファイルを開けない")
	}
	defer func() { _ = file.Close() }()

	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) || !singleLinkFile(opened) {
		return nil, errors.New("固定した結果ファイルを確認できない")
	}
	if opened.Size() <= 0 || opened.Size() > maxResultBytes {
		return nil, errors.New("結果ファイルのサイズが範囲外")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxResultBytes+1))
	if err != nil || int64(len(data)) != opened.Size() {
		return nil, errors.New("固定した結果ファイルを読み切れない")
	}
	return data, nil
}

func singleLinkFile(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1 && info.Mode().IsRegular()
}
