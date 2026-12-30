//go:build darwin || linux

package launchd_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestUsageSubInstall(t *testing.T) {
	for _, shell := range usageShells(t) {
		for _, mode := range []string{usageBoth, usageClaude, usageCodex} {
			t.Run(shell+"/"+mode, func(t *testing.T) {
				f := newUsageFixture(t, mode)
				f.prepare(t, shell)

				if got := f.requireStep(t, shell, "check-markers"); got != "置換漏れなし\n" {
					t.Fatalf("置換確認の成功表示が不一致: %q", got)
				}
				if got := f.requireStep(t, shell, "check-values"); got != "保護先の値を確認しました\n" {
					t.Fatalf("保護先確認の成功表示が不一致: %q", got)
				}
				if got := f.requireStep(t, shell, "start-"+mode); !strings.Contains(got, "serve-double: "+mode+" complete\n") || strings.Contains(got, usageOAuth) {
					t.Fatalf("serve の代役の完了記録がない: %q", got)
				}
			})
		}
	}
}

func TestUsageRejectsEachUnreplacedMarker(t *testing.T) {
	for _, mode := range []string{usageBoth, usageClaude, usageCodex} {
		t.Run(mode, func(t *testing.T) {
			f := newUsageFixture(t, mode)
			f.prepare(t, "/bin/sh")
			locations := usageMarkerLocations(t, mode)
			if mode == usageBoth {
				for marker := range f.markers() {
					if locations[marker] == "" {
						t.Errorf("置換一覧のマーカーが配布物にない: %s", marker)
					}
				}
			}
			for marker, target := range locations {
				t.Run(marker, func(t *testing.T) {
					if _, ok := f.markers()[marker]; !ok {
						t.Fatalf("配布物に置換一覧にないマーカー: %s", marker)
					}
					p := f.path(target)
					original := readUsageFile(t, p)
					rewriteUsageValue(t, p, original, f.replace(marker), marker)
					t.Cleanup(func() { writeFile(t, p, original, 0o600) })

					requireUsageFailure(t, f, "check-markers", "未置換", target)
				})
			}
		})
	}
}

func TestUsageRejectsMissingCheckTarget(t *testing.T) {
	for _, mode := range []string{usageBoth, usageClaude, usageCodex} {
		t.Run(mode, func(t *testing.T) {
			f := newUsageFixture(t, mode)
			f.prepare(t, "/bin/sh")
			targets := []string{"prefix/etc/jobs.json", "prefix/etc/routes.tsv", "prefix/libexec/agent-runner-serve.sh"}
			if mode != usageCodex {
				targets = append(targets, "prefix/libexec/claude-sub-exec.sh")
			}
			if mode != usageClaude {
				targets = append(targets, "codex-config/config.toml")
			}
			for _, target := range targets {
				t.Run(target, func(t *testing.T) {
					p := f.path(target)
					if err := os.Rename(p, p+".saved"); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := os.Rename(p+".saved", p); err != nil {
							t.Error(err)
						}
					})

					requireUsageFailure(t, f, "check-markers", "確認できません", target)
				})
			}
		})
	}
}

func TestUsageRejectsNoncanonicalHomes(t *testing.T) {
	for _, tc := range []struct{ mode, key, dir string }{
		{usageClaude, "AR_USUAL_HOME", "usual home"},
		{usageClaude, "AR_HOME", "state"},
		{usageClaude, "CODEX_SUB_HOME", "codex-home"},
		{usageClaude, "CODEX_SUB_CODEX_HOME", "codex-config"},
		{usageCodex, "CODEX_SUB_HOME", "codex-home"},
		{usageCodex, "CODEX_SUB_CODEX_HOME", "codex-config"},
	} {
		t.Run(tc.mode+"/"+tc.key, func(t *testing.T) {
			f := newUsageFixture(t, tc.mode)
			f.prepare(t, "/bin/sh")
			// 末尾の要素が実ディレクトリでも、親にリンクを含む場合を確認する。
			if err := os.Symlink(f.root, f.path("linked-parent")); err != nil {
				t.Fatal(err)
			}

			for _, invalid := range []string{"missing", "linked-parent/" + tc.dir} {
				requireUsageFailure(t, f, "check-values", tc.key, "", tc.key+"="+f.path(invalid))
			}
		})
	}
}

func TestUsageRejectsWrongClaudeSettings(t *testing.T) {
	f := newUsageFixture(t, usageBoth)
	f.prepare(t, "/bin/sh")
	p := f.path("prefix/etc/jobs.json")
	good := readUsageFile(t, p)
	for _, tc := range []struct{ name, before, after, diagnostic string }{
		{"denyRead", `\",\"` + f.path("codex-home") + `\",`, `\",\"/wrong/home\",`, "denyRead"},
		{"Read", "Read(/" + f.path("codex-home") + "/**)", "Read(//wrong/home/**)", "permissions.deny Read"},
		{"Edit", "Edit(/" + f.path("codex-config") + "/**)", "Edit(//wrong/config/**)", "permissions.deny Edit"},
		{"missing-worktree", "@AGENT-RUNNER-ASSIGNED-WORKTREE@", "/wrong/worktree", "allowRead"},
		{"duplicate-worktree", "@AGENT-RUNNER-ASSIGNED-WORKTREE@", "@AGENT-RUNNER-ASSIGNED-WORKTREE@@AGENT-RUNNER-ASSIGNED-WORKTREE@", "allowRead"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rewriteUsageValue(t, p, good, tc.before, tc.after)

			requireUsageFailure(t, f, "check-values", "claude-sub-code-review", tc.diagnostic)
		})
	}
}

func TestUsageRejectsWrongClaudeProtectionPaths(t *testing.T) {
	f := newUsageFixture(t, usageBoth)
	f.prepare(t, "/bin/sh")
	p := f.path("prefix/etc/jobs.json")
	good := readUsageFile(t, p)
	for _, stage := range []string{"code-review", "implementation"} {
		jobType := "claude-sub-" + stage
		for _, home := range []struct{ variable, dir string }{
			{"AR_USUAL_HOME", "usual home"},
			{"AR_HOME", "state"},
			{"CODEX_SUB_HOME", "codex-home"},
			{"CODEX_SUB_CODEX_HOME", "codex-config"},
		} {
			path := f.path(home.dir)
			for _, rule := range []struct{ before, diagnostic string }{
				{`\",\"` + path + `\",`, "sandbox.filesystem.denyRead"},
				{"Read(/" + path + "/**)", "permissions.deny Read"},
				{"Edit(/" + path + "/**)", "permissions.deny Edit"},
			} {
				t.Run(stage+"/"+home.variable+"/"+rule.diagnostic, func(t *testing.T) {
					rewriteUsageClaudeRule(t, p, good, jobType, rule.before, strings.Replace(rule.before, path, "/wrong/protection-dir", 1))

					requireUsageFailure(t, f, "check-values", jobType, rule.diagnostic+" / "+home.variable)
				})
			}
		}
	}
}

func TestUsageRejectsWrongCodexSettings(t *testing.T) {
	f := newUsageFixture(t, usageCodex)
	f.prepare(t, "/bin/sh")
	p := f.path("codex-config/config.toml")
	good := readUsageFile(t, p)
	home := `"` + f.path("codex-home") + `"`
	codexHome := `"` + f.path("codex-config") + `"`
	for _, tc := range []struct{ name, before, after, diagnostic string }{
		{"shell-HOME", "HOME = " + home, "HOME = " + codexHome, "shell_environment_policy.set HOME"},
		{"denial-path", home + ` = "deny"`, `"/wrong/home" = "deny"`, "CODEX_SUB_HOME"},
		{"denial-missing", home + ` = "deny"`, "", "CODEX_SUB_HOME"},
		{"denial-read", home + ` = "deny"`, home + ` = "read"`, "CODEX_SUB_HOME"},
		{"config-home-denial", codexHome + ` = "deny"`, codexHome + ` = "read"`, "CODEX_SUB_CODEX_HOME"},
		{"stage-override", "[permissions.implementation.filesystem]", "[permissions.implementation.filesystem]\n" + home + ` = "read"`, "CODEX_SUB_HOME"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rewriteUsageValue(t, p, good, tc.before, tc.after)

			requireUsageFailure(t, f, "check-values", "config.toml", tc.diagnostic)
		})
	}
}

func TestUsageRejectsInvalidOAuthBeforeServe(t *testing.T) {
	for _, mode := range []string{usageClaude, usageBoth} {
		for _, tc := range []struct {
			name, content, reason string
			perm                  os.FileMode
		}{
			{"missing", "", "読めません", 0},
			{"unreadable", usageOAuth + "\n", "読めません", 0},
			{"empty", "", "改行", 0o600},
			{"no-line-end", usageOAuth, "改行", 0o600},
			{"multiple-lines", usageOAuth + "\nextra\n", "改行", 0o600},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				if tc.name == "unreadable" && os.Geteuid() == 0 {
					t.Skip("root ではファイルモードによる読取拒否を再現できない")
				}
				f := newUsageFixture(t, mode)
				f.prepare(t, "/bin/sh")
				token := f.path("state/private/claude-oauth-token")
				if tc.name == "missing" {
					if err := os.Remove(token); err != nil {
						t.Fatal(err)
					}
				} else {
					writeFile(t, token, tc.content, tc.perm)
				}
				// serve 本体より手前、起動ラッパーが呼ばれた時点で記録する。
				writeFile(t, f.path("prefix/libexec/agent-runner-serve.sh"), ": > "+shellLiteral(f.path("launch-called"))+"\n", 0o700)

				requireUsageFailure(t, f, "start-"+mode, "claude-oauth-token", tc.reason)
				if _, err := os.Stat(f.path("launch-called")); !os.IsNotExist(err) {
					t.Fatalf("起動ラッパーの呼び出しを否定できない: %v", err)
				}
			})
		}
	}
}

func rewriteUsageValue(t *testing.T, p, good, before, after string) {
	t.Helper()
	if !strings.Contains(good, before) {
		t.Fatalf("変更対象が見つからない: %q", before)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, strings.Replace(good, before, after, 1), 0o600)
}

func usageShells(t *testing.T) []string {
	t.Helper()
	if _, err := exec.LookPath("zsh"); err != nil {
		if _, err := os.Stat("/bin/zsh"); err != nil {
			t.Log("zsh がない環境では sh を実行")
			return []string{"/bin/sh"}
		}
	}
	return []string{"/bin/sh", "zsh"}
}

func requireUsageFailure(t *testing.T, f usageFixture, id, diagnostic, detail string, override ...string) {
	t.Helper()
	var previous usageOutcome
	for i, shell := range usageShells(t) {
		got := f.run(t, shell, id, override...)
		if got.code != 1 || !strings.Contains(got.output, diagnostic) ||
			!strings.Contains(got.output, detail) || strings.Contains(got.output, usageOAuth) {
			t.Fatalf("%s %s: code=%d, output=%q, want %q / %q", shell, id, got.code, got.output, diagnostic, detail)
		}
		if i != 0 && got != previous {
			t.Fatalf("%s: sh と zsh の結果が異なる", id)
		}
		previous = got
	}
}

func TestUsageRejectsModeMismatchWithBrokenProtection(t *testing.T) {
	for _, mode := range []string{usageClaude, usageCodex} {
		t.Run(mode, func(t *testing.T) {
			f := newUsageFixture(t, usageBoth)
			f.prepare(t, "/bin/sh")
			unexpected := usageCodex
			if mode == usageClaude {
				p := f.path("codex-config/config.toml")
				denial := `"` + f.path("codex-config") + `" = "deny"`
				rewriteUsageValue(t, p, readUsageFile(t, p), denial, strings.Replace(denial, `"deny"`, `"read"`, 1)+"\n# EDIT-SCOPE")
			} else {
				unexpected = usageClaude
				p := f.path("prefix/etc/jobs.json")
				good := readUsageFile(t, p)
				denial := `,\"` + f.path("codex-config") + `\"`
				if strings.Count(good, denial) != 2 {
					t.Fatal("両工程の denyRead を変更できない")
				}
				if err := os.Chmod(p, 0o600); err != nil {
					t.Fatal(err)
				}
				writeFile(t, p, strings.ReplaceAll(good, denial, ""), 0o600)
			}

			requireUsageFailure(t, f, "check-values", "AR_SUB_PROFILES", unexpected, "AR_SUB_PROFILES="+mode)
		})
	}
}

func TestUsageRejectsModeWithMissingProfile(t *testing.T) {
	for _, tc := range []struct{ deployed, missing string }{
		{usageClaude, usageCodex},
		{usageCodex, usageClaude},
	} {
		t.Run(tc.missing, func(t *testing.T) {
			f := newUsageFixture(t, tc.deployed)
			f.prepare(t, "/bin/sh")

			requireUsageFailure(t, f, "check-values", "AR_SUB_PROFILES", tc.missing+" の定義がありません", "AR_SUB_PROFILES=both")
		})
	}
}

func TestUsageRejectsUnknownPermissionTable(t *testing.T) {
	f := newUsageFixture(t, usageCodex)
	f.prepare(t, "/bin/sh")
	p := f.path("codex-config/config.toml")
	good := readUsageFile(t, p)
	for _, table := range []string{`[permissions."implementation".filesystem]`, "[permissions.other]", `[ "permissions".implementation.filesystem ]`} {
		t.Run(table, func(t *testing.T) {
			brokenTable := table + "\n" + `"` + f.path("codex-home") + `" = "read"`
			rewriteUsageValue(t, p, good, "[permissions.implementation.filesystem]", brokenTable)

			requireUsageFailure(t, f, "check-values", "config.toml", "permissions の表名")
		})
	}
}
