package resultv1

import (
	"errors"
	"io/fs"
	"regexp"
	"strings"
)

var shaPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Result は両 CLI に共通の v1 結果を表す。
type Result struct {
	Version            int                `json:"version"`
	Stage              string             `json:"stage"`
	TargetSHA          string             `json:"targetSha"`
	RunID              string             `json:"runId"`
	TechnicalVerdict   string             `json:"technicalVerdict"`
	Report             string             `json:"report"`
	UnperformedChecks  []UnperformedCheck `json:"unperformedChecks"`
	Findings           []Finding          `json:"findings"`
	ResolvedFindingIDs []string           `json:"resolvedFindingIds"`
	ChangeSummary      string             `json:"changeSummary"`
	CommitMessage      string             `json:"commitMessage"`
}

// UnperformedCheck は未実施の割当検証を表す。
type UnperformedCheck struct {
	ID      string `json:"checkId"`
	Content string `json:"content"`
	Reason  string `json:"reason"`
}

// Finding は今回のレビューで継続または新規と分類した指摘を表す。
type Finding struct {
	PriorFinding
	Origin string `json:"origin"`
}

func (r Result) validate(reservation Reservation, stage string) error {
	if r.Version != 1 || strings.TrimSpace(r.Report) == "" {
		return errors.New("結果の版または報告が不正")
	}
	switch r.TechnicalVerdict {
	case "PASS", "REVISE", "ESCALATE":
	default:
		return errors.New("技術判定が不正")
	}
	a := reservation.Assignment
	if r.Stage != stage || r.TargetSHA != a.TargetSHA || r.RunID != a.ReservationID {
		return errors.New("結果を割当の工程・SHA・予約 ID と照合できない")
	}
	if err := r.verifyChecks(a.Checks); err != nil {
		return err
	}
	if stage == "implementation" {
		return r.verifyImplementation(a.PriorFindings, reservation.WorktreeChanged)
	}
	return r.verifyReview(a.PriorFindings)
}

func (r Result) verifyChecks(checks []Check) error {
	if checks == nil {
		return errors.New("検証の割当が欠落")
	}
	remaining := make(map[string]Check, len(checks))
	for _, check := range checks {
		if check.ID == "" || check.Content == "" || (check.Owner != "job" && check.Owner != "caller") {
			return errors.New("検証の割当が不正")
		}
		if _, duplicate := remaining[check.ID]; duplicate {
			return errors.New("検証の割当 ID が重複")
		}
		remaining[check.ID] = check
	}
	for _, item := range r.UnperformedChecks {
		check, exists := remaining[item.ID]
		if !exists || item.Content != check.Content || strings.TrimSpace(item.Reason) == "" {
			return errors.New("未実施検証を割当と照合できない")
		}
		if check.Owner == "job" && r.TechnicalVerdict == "PASS" {
			return errors.New("ジョブ担当の未実施検証がある PASS は受領できない")
		}
		delete(remaining, item.ID)
	}
	for _, check := range remaining {
		if check.Owner == "caller" {
			return errors.New("呼出元担当の未実施検証が欠落")
		}
	}
	return nil
}

func (r Result) verifyImplementation(prior []PriorFinding, changed *bool) error {
	if prior == nil || len(prior) != 0 || len(r.Findings) != 0 || len(r.ResolvedFindingIDs) != 0 {
		return errors.New("実装の指摘配列はすべて空が必要")
	}
	if changed == nil || strings.TrimSpace(r.ChangeSummary) == "" {
		return errors.New("独立した差分確認と変更要約が必要")
	}
	if (*changed && strings.TrimSpace(r.CommitMessage) == "") || (!*changed && r.CommitMessage != "") {
		return errors.New("差分の有無とコミットメッセージ案が一致しない")
	}
	return nil
}

func (r Result) verifyReview(prior []PriorFinding) error {
	if r.ChangeSummary != "" || r.CommitMessage != "" {
		return errors.New("レビューの変更要約とコミットメッセージ案は空が必要")
	}
	remaining, err := priorIDs(prior)
	if err != nil {
		return err
	}
	if err := r.verifyFindings(remaining); err != nil {
		return err
	}
	for _, id := range r.ResolvedFindingIDs {
		if _, exists := remaining[id]; !exists {
			return errors.New("解消した指摘 ID が未知または重複")
		}
		delete(remaining, id)
	}
	if len(remaining) != 0 {
		return errors.New("継続または解消に分類されていない前回指摘がある")
	}
	return nil
}

func priorIDs(prior []PriorFinding) (map[string]struct{}, error) {
	if prior == nil {
		return nil, errors.New("前回指摘の割当が欠落")
	}
	ids := make(map[string]struct{}, len(prior))
	for _, finding := range prior {
		if !finding.valid() {
			return nil, errors.New("前回指摘の割当が不正")
		}
		if _, duplicate := ids[finding.ID]; duplicate {
			return nil, errors.New("前回指摘の割当 ID が重複")
		}
		ids[finding.ID] = struct{}{}
	}
	return ids, nil
}

func (r Result) verifyFindings(remaining map[string]struct{}) error {
	seen := make(map[string]struct{}, len(r.Findings))
	blocking := false
	for _, f := range r.Findings {
		if !f.valid() {
			return errors.New("今回の指摘が不正")
		}
		if _, duplicate := seen[f.ID]; duplicate {
			return errors.New("今回の指摘 ID が重複")
		}
		_, prior := remaining[f.ID]
		if (prior && f.Origin != "continued") || (!prior && f.Origin != "new") {
			return errors.New("指摘の新規・継続区分が前回の ID と不一致")
		}
		seen[f.ID] = struct{}{}
		delete(remaining, f.ID)
		blocking = blocking || f.Severity == "blocking"
	}
	if (blocking && r.TechnicalVerdict == "PASS") || (!blocking && r.TechnicalVerdict == "REVISE") {
		return errors.New("レビューの技術判定と blocking 指摘が不一致")
	}
	return nil
}

func (f PriorFinding) valid() bool {
	if f.ID == "" || f.Content == "" || (f.Severity != "blocking" && f.Severity != "advisory") {
		return false
	}
	return f.Location == nil || (*f.Location != "." && fs.ValidPath(*f.Location) && !strings.ContainsRune(*f.Location, 0))
}
