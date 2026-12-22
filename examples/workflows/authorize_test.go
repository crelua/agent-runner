//go:build unix

package workflows_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// jobTypes は既存の 14 種別（旧名互換の検証用）。製品側の一覧に依存しない独立した期待値として持つ。
var jobTypes = []string{
	"claude-pre-investigation", "claude-implementation-planning", "claude-plan-review", "claude-implementation",
	"claude-code-review", "claude-integration-test", "claude-security-audit",
	"codex-pre-investigation", "codex-implementation-planning", "codex-plan-review", "codex-implementation",
	"codex-code-review", "codex-integration-test", "codex-security-audit",
}

// submittedPayload は POST /jobs の本文。未知フィールドの混入も検出するため map で比較する。
func decodePayload(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("送信本文が JSON でない: %v", err)
	}
	return payload
}

func wantPayload(selector, jobType, issueNumber, eventName, runID string) map[string]any {
	return map[string]any{
		"type":           jobType,
		"params":         map[string]any{"issue_number": issueNumber},
		"workDir":        "issue-" + issueNumber,
		"idempotencyKey": "gh:" + testRepositoryID + ":" + eventName + ":" + runID + ":" + selector,
	}
}

// requireSubmittedOnce は認可・送信が成功し、受信先が期待どおりの要求を1件だけ受けたことを確認する。
func requireSubmittedOnce(t *testing.T, result runResult, recv *receiver, want map[string]any) []byte {
	t.Helper()
	if result.authorize.code != 0 || result.authorize.stdout != "" || result.authorize.stderr != "" {
		t.Fatalf("認可ステップ = %d/%q/%q; want 0/\"\"/\"\"",
			result.authorize.code, result.authorize.stdout, result.authorize.stderr)
	}
	if !result.submitted || result.submit.code != 0 || result.submit.stderr != "" ||
		result.submit.stdout != `{"id":"5","state":"queued"}`+"\n" {
		t.Fatalf("送信ステップ = %v %d/%q/%q; want 受付の id/state だけ",
			result.submitted, result.submit.code, result.submit.stdout, result.submit.stderr)
	}
	requests := recv.received()
	if len(requests) != 1 {
		t.Fatalf("受信件数 = %d; want 1", len(requests))
	}
	req := requests[0]
	if req.method != http.MethodPost || req.path != "/jobs" || req.auth != "Bearer "+testToken ||
		req.contentType != "application/json" {
		t.Errorf("要求 = %s %s auth=%q type=%q", req.method, req.path, req.auth, req.contentType)
	}
	if got := decodePayload(t, req.body); !reflect.DeepEqual(got, want) {
		t.Errorf("送信本文 = %v; want %v", got, want)
	}
	return req.body
}

func TestDispatchSubmitsEachJobTypeOnce(t *testing.T) {
	w := loadWorkflow(t)
	for _, jobType := range jobTypes {
		t.Run(jobType, func(t *testing.T) {
			recv := newReceiver(t)

			result := runWorkflow(t, w, dispatchEvent(jobType, "42"), recv)

			wantOut := "selector=" + jobType + "\njob_type=" + jobType + "\nissue_number=42\n"
			if result.outputs != wantOut {
				t.Errorf("認可の出力 = %q; want %q", result.outputs, wantOut)
			}
			requireSubmittedOnce(t, result, recv, wantPayload(jobType, jobType, "42", "workflow_dispatch", testRunID))
		})
	}
}

func TestLabelSubmitsEachJobTypeOnce(t *testing.T) {
	w := loadWorkflow(t)
	for _, jobType := range jobTypes {
		t.Run(jobType, func(t *testing.T) {
			recv := newReceiver(t)

			result := runWorkflow(t, w, labelEvent("agent:"+jobType, "1203"), recv)

			wantOut := "selector=" + jobType + "\njob_type=" + jobType + "\nissue_number=1203\n"
			if result.outputs != wantOut {
				t.Errorf("認可の出力 = %q; want %q", result.outputs, wantOut)
			}
			requireSubmittedOnce(t, result, recv, wantPayload(jobType, jobType, "1203", "issues", testRunID))
		})
	}
}

func TestBothEntrancesMatchForDefaultOverrideAndLegacy(t *testing.T) {
	w := loadWorkflow(t)
	cases := []struct {
		name     string
		selector string
		wantType string
	}{
		{"工程既定", "implementation", "claude-implementation"},
		{"明示上書き", "implementation@codex-default", "codex-implementation"},
		{"別工程既定", "code-review", "codex-code-review"},
		{"別工程上書き", "code-review@claude-default", "claude-code-review"},
		{"旧名", "codex-implementation", "codex-implementation"},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/dispatch", func(t *testing.T) {
			recv := newReceiver(t)
			result := runWorkflow(t, w, dispatchEvent(tc.selector, "42"), recv)
			requireSubmittedOnce(t, result, recv, wantPayload(tc.selector, tc.wantType, "42", "workflow_dispatch", testRunID))
		})
		t.Run(tc.name+"/label", func(t *testing.T) {
			recv := newReceiver(t)
			result := runWorkflow(t, w, labelEvent("agent:"+tc.selector, "42"), recv)
			requireSubmittedOnce(t, result, recv, wantPayload(tc.selector, tc.wantType, "42", "issues", testRunID))
		})
	}
}

// TestFictionalCLITableAuthorizesBothEntrances は公式14種を一切含まない架空の CLI・profile 表で
// 両入口が認可・送信でき、意図した具体 type が送られることを確認する（A04）。
func TestFictionalCLITableAuthorizesBothEntrances(t *testing.T) {
	w := loadWorkflow(t)
	routes := writeRoutesFile(t, strings.Join([]string{
		"stage-alpha\tacme-cli-stage-alpha",
		"stage-alpha@turbo\tzeta-cli-stage-alpha-turbo",
		"legacy-alpha\tacme-cli-stage-alpha",
	}, "\n")+"\n")

	cases := []struct {
		selector string
		wantType string
	}{
		{"stage-alpha", "acme-cli-stage-alpha"},
		{"stage-alpha@turbo", "zeta-cli-stage-alpha-turbo"},
		{"legacy-alpha", "acme-cli-stage-alpha"},
	}
	for _, tc := range cases {
		t.Run("dispatch/"+tc.selector, func(t *testing.T) {
			recv := newReceiver(t)
			result := runWorkflowWithRoutes(t, w, dispatchEvent(tc.selector, "15"), recv, routes)
			requireSubmittedOnce(t, result, recv, wantPayload(tc.selector, tc.wantType, "15", "workflow_dispatch", testRunID))
		})
		t.Run("label/"+tc.selector, func(t *testing.T) {
			recv := newReceiver(t)
			result := runWorkflowWithRoutes(t, w, labelEvent("agent:"+tc.selector, "15"), recv, routes)
			requireSubmittedOnce(t, result, recv, wantPayload(tc.selector, tc.wantType, "15", "issues", testRunID))
		})
	}
}

// TestSwappingRoutesTableSwitchesAllowedSelectors はスクリプト・workflow を同一のまま表だけ交換し、
// 両入口で旧 selector が拒否・送信ゼロとなり、新 selector が認可・送信されることを確認する（A04）。
func TestSwappingRoutesTableSwitchesAllowedSelectors(t *testing.T) {
	w := loadWorkflow(t)
	tableA := writeRoutesFile(t, "alpha-task\trunner-one-alpha\nalpha-task@pro\trunner-two-alpha-pro\n")
	tableB := writeRoutesFile(t, "beta-task\trunner-three-beta\nbeta-task@lite\trunner-four-beta-lite\n")

	// 表 A で許可される selector が、表 B へ交換すると両入口で拒否される。
	for _, ev := range []event{
		dispatchEvent("alpha-task", "21"),
		dispatchEvent("alpha-task@pro", "21"),
		labelEvent("agent:alpha-task", "21"),
		labelEvent("agent:alpha-task@pro", "21"),
	} {
		recvA := newReceiver(t)
		resA := runWorkflowWithRoutes(t, w, ev, recvA, tableA)
		if resA.authorize.code != 0 || !resA.submitted || resA.submit.code != 0 {
			t.Fatalf("表 A で認可・送信に失敗: auth=%d submit=%v/%d", resA.authorize.code, resA.submitted, resA.submit.code)
		}

		recvB := newReceiver(t)
		resB := runWorkflowWithRoutes(t, w, ev, recvB, tableB)
		requireDenied(t, resB, recvB, "job_type")
	}

	// 表 B で新 selector が両入口から認可・送信される。
	for _, tc := range []struct {
		name string
		ev   event
		sel  string
		typ  string
	}{
		{"dispatch既定", dispatchEvent("beta-task", "22"), "beta-task", "runner-three-beta"},
		{"dispatch上書き", dispatchEvent("beta-task@lite", "22"), "beta-task@lite", "runner-four-beta-lite"},
		{"label既定", labelEvent("agent:beta-task", "22"), "beta-task", "runner-three-beta"},
		{"label上書き", labelEvent("agent:beta-task@lite", "22"), "beta-task@lite", "runner-four-beta-lite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recv := newReceiver(t)
			res := runWorkflowWithRoutes(t, w, tc.ev, recv, tableB)
			wantEvent := "workflow_dispatch"
			if strings.HasPrefix(tc.name, "label") {
				wantEvent = "issues"
			}
			requireSubmittedOnce(t, res, recv, wantPayload(tc.sel, tc.typ, "22", wantEvent, testRunID))
		})
	}
}

// deniedCase は送信 0 件となるべき入力。reason は拒否時に出る固定分類。
type deniedCase struct {
	name   string
	ev     event
	reason string
}

// requireDenied は認可が固定分類で拒否され、出力・送信が 0 件であることを確認する。
func requireDenied(t *testing.T, result runResult, recv *receiver, reason string) {
	t.Helper()
	if result.authorize.code != 1 || result.authorize.stdout != "" ||
		result.authorize.stderr != "unauthorized: "+reason+"\n" {
		t.Errorf("認可ステップ = %d/%q/%q; want 1/\"\"/%q",
			result.authorize.code, result.authorize.stdout, result.authorize.stderr, "unauthorized: "+reason+"\n")
	}
	if result.outputs != "" || result.submitted {
		t.Errorf("拒否時の出力 = %q, 送信ステップ実行 = %v; want なし", result.outputs, result.submitted)
	}
	if n := len(recv.received()); n != 0 {
		t.Errorf("受信件数 = %d; want 0", n)
	}
}

func runDeniedCases(t *testing.T, cases []deniedCase) {
	t.Helper()
	w := loadWorkflow(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recv := newReceiver(t)

			result := runWorkflow(t, w, tc.ev, recv)

			requireDenied(t, result, recv, tc.reason)
		})
	}
}

func TestDispatchDenied(t *testing.T) {
	ok := dispatchEvent("claude-implementation", "42")
	runDeniedCases(t, []deniedCase{
		{"main 以外のブランチ", ok.with(map[string]string{"github.ref": "refs/heads/feature"}), "ref"},
		{"同名タグ", ok.with(map[string]string{"github.ref": "refs/tags/main"}), "ref"},
		{"ref の大小文字違い", ok.with(map[string]string{"github.ref": "refs/heads/Main"}), "ref"},
		{"bot", ok.with(map[string]string{"github.event.sender.type": "Bot"}), "sender"},
		{"sender.type の大小文字違い", ok.with(map[string]string{"github.event.sender.type": "user"}), "sender"},
		{"sender と actor の ID 不一致", ok.with(map[string]string{"github.actor_id": "4243"}), "sender"},
		{"再実行者が元の起動者と異なる", ok.with(map[string]string{"github.triggering_actor": "other-human"}), "actor"},
		{"未知の種別", dispatchEvent("claude-deploy", "42"), "job_type"},
		{"種別の大小文字違い", dispatchEvent("Claude-implementation", "42"), "job_type"},
		{"プロファイル名の大小文字違い", dispatchEvent("implementation@Codex-default", "42"), "job_type"},
		{"種別の前後空白", dispatchEvent(" claude-implementation", "42"), "job_type"},
		{"種別が空", dispatchEvent("", "42"), "job_type"},
		{"Issue 番号が空", dispatchEvent("claude-implementation", ""), "issue_number"},
		{"Issue 番号 0", dispatchEvent("claude-implementation", "0"), "issue_number"},
		{"Issue 番号の先頭ゼロ", dispatchEvent("claude-implementation", "042"), "issue_number"},
		{"Issue 番号の符号", dispatchEvent("claude-implementation", "+42"), "issue_number"},
		{"Issue 番号の負数", dispatchEvent("claude-implementation", "-42"), "issue_number"},
		{"Issue 番号の空白区切り", dispatchEvent("claude-implementation", "4 2"), "issue_number"},
		{"Issue 番号の改行", dispatchEvent("claude-implementation", "42\nissue_number=7"), "issue_number"},
		{"Issue 番号の全角数字", dispatchEvent("claude-implementation", "４２"), "issue_number"},
		{"別イベント", ok.with(map[string]string{"github.event_name": "push"}), "event"},
	})
}

func TestLabelDenied(t *testing.T) {
	ok := labelEvent("agent:codex-code-review", "7")
	runDeniedCases(t, []deniedCase{
		{"ラベル削除", ok.with(map[string]string{"github.event.action": "unlabeled"}), "action"},
		{"Issue 作成", ok.with(map[string]string{"github.event.action": "opened"}), "action"},
		{"bot", ok.with(map[string]string{"github.event.sender.type": "Bot"}), "sender"},
		{"許可表にない sender", ok.with(map[string]string{"github.event.sender.id": "5", "github.actor_id": "5"}), "sender"},
		{"main 以外", ok.with(map[string]string{"github.ref": "refs/heads/dev"}), "ref"},
		{"再実行者が元の付与者と異なる", ok.with(map[string]string{"github.triggering_actor": "other-human"}), "actor"},
		{"接頭辞なし", labelEvent("codex-code-review", "7"), "label"},
		{"接頭辞の大小文字違い", labelEvent("Agent:codex-code-review", "7"), "label"},
		{"種別の大小文字違い", labelEvent("agent:Codex-code-review", "7"), "job_type"},
		{"接頭辞後の空白", labelEvent("agent: codex-code-review", "7"), "job_type"},
		{"末尾空白", labelEvent("agent:codex-code-review ", "7"), "job_type"},
		{"種別の部分一致", labelEvent("agent:codex-code", "7"), "job_type"},
		{"種別の連結", labelEvent("agent:codex-code-review,agent:claude-implementation", "7"), "job_type"},
		{"未知の種別", labelEvent("agent:codex-deploy", "7"), "job_type"},
		{"Issue 番号の先頭ゼロ", labelEvent("agent:codex-code-review", "07"), "issue_number"},
		{"Issue 番号が空", labelEvent("agent:codex-code-review", ""), "issue_number"},
	})
}

func TestBrokenRoutesTableDeniedWithZeroSubmissions(t *testing.T) {
	w := loadWorkflow(t)
	missingPath := filepath.Join(t.TempDir(), "missing-routes.tsv")
	dirPath := t.TempDir()

	badContents := map[string]string{
		"空ファイル":      "",
		"空行を含む":      "alpha\trunner-a\n\nbeta\trunner-b\n",
		"タブなし":       "alpha runner-a\n",
		"タブ2個":       "alpha\trunner-a\textra\n",
		"CRを含む":      "alpha\trunner-a\r\n",
		"大文字を含む":     "Alpha\trunner-a\n",
		"先頭ハイフン":     "-alpha\trunner-a\n",
		"@が2個":       "alpha@p1@p2\trunner-a\n",
		"重複selector": "alpha\trunner-a\nbeta\trunner-b\nalpha\trunner-c\n",
	}

	for name, content := range badContents {
		t.Run(name, func(t *testing.T) {
			path := writeRoutesFile(t, content)
			for _, ev := range []event{dispatchEvent("alpha", "10"), labelEvent("agent:alpha", "10")} {
				recv := newReceiver(t)
				result := runWorkflowWithRoutes(t, w, ev, recv, path)
				requireDenied(t, result, recv, "routes")
			}
		})
	}
	for name, path := range map[string]string{
		"表欠損":      missingPath,
		"ディレクトリ指定": dirPath,
	} {
		t.Run(name, func(t *testing.T) {
			recv := newReceiver(t)
			result := runWorkflowWithRoutes(t, w, dispatchEvent("alpha", "10"), recv, path)
			requireDenied(t, result, recv, "routes")
		})
	}
}

func TestLabelDeniedForBrokenAllowlist(t *testing.T) {
	var cases []deniedCase
	for name, allowlist := range map[string]string{
		"未設定（空文字列）":   "",
		"空白のみ":        " \t\n ",
		"カンマ区切り":      "17," + testSenderID,
		"先頭ゼロの要素":     "17 0" + testSenderID,
		"0 の要素":       "0 " + testSenderID,
		"数字以外の要素":     testSenderID + " octo-human",
		"CR を含む要素":    testSenderID + "\r\n17",
		"ワイルドカード":     "*",
		"全角数字の要素":     "１７ " + testSenderID,
		"負数の要素":       "-17 " + testSenderID,
		"コマンド置換に見える値": "$(echo " + testSenderID + ")",
	} {
		ev := labelEvent("agent:claude-plan-review", "3").with(map[string]string{
			"vars.AGENT_RUNNER_ALLOWED_SENDER_IDS": allowlist,
		})
		cases = append(cases, deniedCase{name: name, ev: ev, reason: "allowlist"})
	}
	runDeniedCases(t, cases)
}

func TestLabelDeniedForPartialAllowlistMatch(t *testing.T) {
	ok := labelEvent("agent:claude-plan-review", "3")
	runDeniedCases(t, []deniedCase{
		{"許可 ID の接頭辞", ok.with(map[string]string{"vars.AGENT_RUNNER_ALLOWED_SENDER_IDS": "42420"}), "sender"},
		{"許可 ID の一部", ok.with(map[string]string{"vars.AGENT_RUNNER_ALLOWED_SENDER_IDS": "424"}), "sender"},
		{"許可 ID の末尾", ok.with(map[string]string{"vars.AGENT_RUNNER_ALLOWED_SENDER_IDS": "14242 1"}), "sender"},
		{"login を許可表に記載", ok.with(map[string]string{"vars.AGENT_RUNNER_ALLOWED_SENDER_IDS": "1 2"}), "sender"},
	})
}

func TestLabelAllowsWhitespaceSeparatedAllowlist(t *testing.T) {
	w := loadWorkflow(t)
	for name, allowlist := range map[string]string{
		"単一要素":   testSenderID,
		"先頭":     testSenderID + " 17",
		"末尾":     "17 " + testSenderID,
		"連続空白":   "17   " + testSenderID + "  99",
		"タブと改行":  "17\t" + testSenderID + "\n99\n",
		"前後の空白":  "  " + testSenderID + "  ",
		"重複した要素": testSenderID + " " + testSenderID,
	} {
		t.Run(name, func(t *testing.T) {
			recv := newReceiver(t)
			ev := labelEvent("agent:claude-plan-review", "3").with(map[string]string{
				"vars.AGENT_RUNNER_ALLOWED_SENDER_IDS": allowlist,
			})

			result := runWorkflow(t, w, ev, recv)

			requireSubmittedOnce(t, result, recv, wantPayload("claude-plan-review", "claude-plan-review", "3", "issues", testRunID))
		})
	}
}

// TestInputsAreNotEvaluatedAsCode はイベント値をシェルのコードとして評価しないことを、
// 評価されれば作られるはずの目印ファイルが作られないことで確認する。
func TestInputsAreNotEvaluatedAsCode(t *testing.T) {
	w := loadWorkflow(t)
	marker := filepath.Join(t.TempDir(), "evaluated")
	payloads := []string{"$(touch " + marker + ")", "`touch " + marker + "`", "1; touch " + marker, "${IFS}touch${IFS}" + marker}
	for _, payload := range payloads {
		cases := []deniedCase{
			{"種別", dispatchEvent(payload, "42"), "job_type"},
			{"Issue 番号", dispatchEvent("claude-implementation", payload), "issue_number"},
			{"ラベル", labelEvent("agent:"+payload, "7"), "job_type"},
			{"ラベルの Issue 番号", labelEvent("agent:claude-implementation", payload), "issue_number"},
			{"許可表", labelEvent("agent:claude-implementation", "7").with(map[string]string{
				"vars.AGENT_RUNNER_ALLOWED_SENDER_IDS": payload + " " + testSenderID,
			}), "allowlist"},
		}
		for _, tc := range cases {
			t.Run(tc.name+"/"+payload, func(t *testing.T) {
				recv := newReceiver(t)

				result := runWorkflow(t, w, tc.ev, recv)

				requireDenied(t, result, recv, tc.reason)
				if strings.Contains(result.authorize.stderr, payload) {
					t.Errorf("拒否時に入力値を再掲した: %q", result.authorize.stderr)
				}
				if _, err := os.Stat(marker); !os.IsNotExist(err) {
					t.Fatalf("入力値がコードとして評価された（目印ファイルの状態: %v）", err)
				}
			})
		}
	}
}

func TestRerunResendsSameKeyAndContent(t *testing.T) {
	w := loadWorkflow(t)
	for name, ev := range map[string]event{
		"手動":  dispatchEvent("codex-implementation", "88"),
		"ラベル": labelEvent("agent:codex-implementation", "88"),
	} {
		t.Run(name, func(t *testing.T) {
			recv := newReceiver(t, acceptedResponse, response{status: http.StatusOK, body: `{"id":"5","state":"running"}`})

			first := runWorkflow(t, w, ev, recv)
			rerun := runWorkflow(t, w, ev, recv)

			if first.submit.code != 0 || rerun.submit.code != 0 || rerun.submit.stdout != `{"id":"5","state":"running"}`+"\n" {
				t.Fatalf("初回/再実行の送信 = %d/%d %q; want 両方成功", first.submit.code, rerun.submit.code, rerun.submit.stdout)
			}
			requests := recv.received()
			if len(requests) != 2 || string(requests[0].body) != string(requests[1].body) {
				t.Fatalf("再実行の本文が初回と一致しない: %d 件 %q", len(requests), requests)
			}
		})
	}
}

// TestRerunAfterRouteChangeReturnsConflictWithSameKey は表切替で同一 selector の解決先が変わった場合、
// Re-run で同一キー＋異なる type が送られ、409 で非ゼロ停止することを確認する。
func TestRerunAfterRouteChangeReturnsConflictWithSameKey(t *testing.T) {
	w := loadWorkflow(t)
	routesBefore := writeRoutesFile(t, "implementation\tclaude-implementation\n")
	routesAfter := writeRoutesFile(t, "implementation\tcodex-implementation\n")

	recv := newReceiver(t,
		acceptedResponse,
		response{status: http.StatusConflict, body: `{"error":"idempotency_conflict"}`},
	)
	ev := dispatchEvent("implementation", "88")

	first := runWorkflowWithRoutes(t, w, ev, recv, routesBefore)
	rerun := runWorkflowWithRoutes(t, w, ev, recv, routesAfter)

	if first.submit.code != 0 {
		t.Fatalf("初回の送信 = %d; want 0", first.submit.code)
	}
	if rerun.authorize.code != 0 || !rerun.submitted || rerun.submit.code != 1 || rerun.submit.stderr != "idempotency_conflict\n" {
		t.Fatalf("再実行 = auth=%d submitted=%v submit=%d/%q; want submit=1/idempotency_conflict",
			rerun.authorize.code, rerun.submitted, rerun.submit.code, rerun.submit.stderr)
	}
	requests := recv.received()
	if len(requests) != 2 {
		t.Fatalf("受信件数 = %d; want 2", len(requests))
	}
	firstPayload := decodePayload(t, requests[0].body)
	rerunPayload := decodePayload(t, requests[1].body)
	if firstPayload["idempotencyKey"] != rerunPayload["idempotencyKey"] {
		t.Errorf("冪等キーが変わった: %v vs %v", firstPayload["idempotencyKey"], rerunPayload["idempotencyKey"])
	}
	if firstPayload["type"] == rerunPayload["type"] {
		t.Errorf("解決先が変わっていない: %v", rerunPayload["type"])
	}
}

func TestNewRunUsesDifferentKey(t *testing.T) {
	w := loadWorkflow(t)
	recv := newReceiver(t)
	ev := labelEvent("agent:claude-code-review", "64")

	runWorkflow(t, w, ev, recv)
	runWorkflow(t, w, ev.with(map[string]string{"github.run_id": "778"}), recv)

	requests := recv.received()
	if len(requests) != 2 {
		t.Fatalf("受信件数 = %d; want 2", len(requests))
	}
	if got := decodePayload(t, requests[1].body); !reflect.DeepEqual(got, wantPayload("claude-code-review", "claude-code-review", "64", "issues", "778")) {
		t.Errorf("新しい run の本文 = %v", got)
	}
	if string(requests[0].body) == string(requests[1].body) {
		t.Error("新しい run の冪等キーが元の run と同じ")
	}
}

func TestRerunAfterAllowlistRevocationIsDenied(t *testing.T) {
	w := loadWorkflow(t)
	recv := newReceiver(t)
	ev := labelEvent("agent:claude-security-audit", "12")
	revoked := ev.with(map[string]string{"vars.AGENT_RUNNER_ALLOWED_SENDER_IDS": "17 99"})

	first := runWorkflow(t, w, ev, recv)
	rerun := runWorkflow(t, w, revoked, recv)

	if first.submit.code != 0 {
		t.Fatalf("初回の送信 = %d; want 0", first.submit.code)
	}
	if rerun.authorize.code != 1 || rerun.authorize.stderr != "unauthorized: sender\n" || rerun.submitted {
		t.Errorf("取消し後の再実行 = %d/%q 送信=%v; want 拒否", rerun.authorize.code, rerun.authorize.stderr, rerun.submitted)
	}
	if n := len(recv.received()); n != 1 {
		t.Errorf("受信件数 = %d; want 1（初回のみ）", n)
	}
}

func TestSubmitFailurePropagates(t *testing.T) {
	w := loadWorkflow(t)
	cases := []struct {
		name       string
		resp       response
		token      string
		wantCode   int
		wantStderr string
		wantCalls  int
	}{
		{"409 内容不一致", response{http.StatusConflict, `{"error":"idempotency_conflict"}`}, testToken, 1, "idempotency_conflict\n", 1},
		{"503", response{http.StatusServiceUnavailable, `{"error":"unavailable"}`}, testToken, 1, "unavailable\n", 1},
		{"401", response{http.StatusUnauthorized, `{"error":"unauthorized"}`}, testToken, 1, "unauthorized\n", 1},
		{"不正な応答", response{http.StatusCreated, `{"id":"0","state":"queued"}`}, testToken, 1, "invalid_response\n", 1},
		{"Secret 未設定", acceptedResponse, "", 2, "invalid_config\n", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recv := newReceiver(t, tc.resp)
			ev := dispatchEvent("claude-integration-test", "5").with(map[string]string{"secrets.AGENT_RUNNER_TOKEN": tc.token})

			result := runWorkflow(t, w, ev, recv)

			if !result.submitted || result.submit.code != tc.wantCode || result.submit.stdout != "" ||
				result.submit.stderr != tc.wantStderr {
				t.Errorf("送信ステップ = %v %d/%q/%q; want %d/\"\"/%q", result.submitted,
					result.submit.code, result.submit.stdout, result.submit.stderr, tc.wantCode, tc.wantStderr)
			}
			if n := len(recv.received()); n != tc.wantCalls {
				t.Errorf("受信件数 = %d; want %d", n, tc.wantCalls)
			}
		})
	}
}

// TestSubmitStepRevalidatesInputs は送信ステップが認可の出力や routes.tsv の対応を再検証し、
// 不正な値では submit を起動しないことを確認する。
func TestSubmitStepRevalidatesInputs(t *testing.T) {
	w := loadWorkflow(t)
	submit := w.step(t, "Submit job")
	routes := defaultRoutesFile(t)
	valid := dispatchEvent("implementation", "42").with(map[string]string{
		"steps.authorize.outputs.selector":     "implementation",
		"steps.authorize.outputs.job_type":     "claude-implementation",
		"steps.authorize.outputs.issue_number": "42",
	})
	for name, overrides := range map[string]map[string]string{
		"未知の selector": {"steps.authorize.outputs.selector": "deploy"},
		"selector と type 不一致": {
			"steps.authorize.outputs.selector": "implementation",
			"steps.authorize.outputs.job_type": "codex-implementation",
		},
		"selector が空": {"steps.authorize.outputs.selector": ""},
		"種別が空":        {"steps.authorize.outputs.job_type": ""},
		"Issue 番号不正":  {"steps.authorize.outputs.issue_number": "042"},
		"別イベント":       {"github.event_name": "pull_request_target"},
		"リポジトリ ID 不正": {"github.repository_id": "0"},
		"run ID 不正":   {"github.run_id": "77a"},
	} {
		t.Run(name, func(t *testing.T) {
			recv := newReceiver(t)

			result := runStep(t, submit, resolveEnv(t, submit, valid.with(overrides), recv, routes))

			if result.code != 2 || result.stdout != "" || result.stderr != "invalid_submission\n" {
				t.Errorf("送信ステップ = %d/%q/%q; want 2/\"\"/\"invalid_submission\\n\"", result.code, result.stdout, result.stderr)
			}
			if n := len(recv.received()); n != 0 {
				t.Errorf("受信件数 = %d; want 0", n)
			}
		})
	}
}

func TestScriptRejectsInvalidInvocation(t *testing.T) {
	script, err := filepath.Abs(scriptFile)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "out")
	cases := []struct {
		name string
		env  []string
		args []string
		want string
	}{
		{"モードなし", nil, nil, "usage\n"},
		{"未知のモード", nil, []string{"run"}, "usage\n"},
		{"余剰引数", nil, []string{"authorize", "extra"}, "usage\n"},
		{"GITHUB_OUTPUT なし", nil, []string{"authorize"}, "invalid_environment\n"},
		{"GITHUB_OUTPUT が相対パス", []string{"GITHUB_OUTPUT=out"}, []string{"authorize"}, "invalid_environment\n"},
		{"submit の実体なし", []string{"GITHUB_OUTPUT=" + output}, []string{"submit"}, "invalid_environment\n"},
		{"submit の実体が相対パス", []string{"AGENT_RUNNER_BIN=agent-runner"}, []string{"submit"}, "invalid_environment\n"},
		{"routes.tsv が相対パス", []string{
			"GITHUB_OUTPUT=" + output,
			"AR_EVENT_NAME=workflow_dispatch",
			"AR_REF=refs/heads/main",
			"AR_ACTOR=octo-human",
			"AR_ACTOR_ID=4242",
			"AR_TRIGGERING_ACTOR=octo-human",
			"AR_SENDER_TYPE=User",
			"AR_SENDER_ID=4242",
			"AR_INPUT_JOB_TYPE=implementation",
			"AR_INPUT_ISSUE_NUMBER=42",
			"AGENT_RUNNER_ROUTES_FILE=routes.tsv",
		}, []string{"authorize"}, "invalid_environment\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := runScript(t, tc.env, append([]string{script}, tc.args...)...)

			if result.code != 2 || result.stdout != "" || result.stderr != tc.want {
				t.Errorf("結果 = %d/%q/%q; want 2/\"\"/%q", result.code, result.stdout, result.stderr, tc.want)
			}
		})
	}
}
