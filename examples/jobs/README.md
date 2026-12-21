# 公式ジョブプロファイル

`profiles.json` は配布サンプルの編集元です。各 CLI の工程別定義に実行ファイル、権限、環境、期限、stdin を持たせ、プロファイルに固定のモデル・推論レベル引数を持たせます。

| CLI | 調査時のバージョン | モデル | 推論レベル | 一次実測の範囲 |
| --- | --- | --- | --- | --- |
| Codex CLI | 0.174.0 | `gpt-6.2-sol` | `high` | 起動ヘッダーで `-m` と `-c model_reasoning_effort=high` による値の反映を確認。モデル名は調査環境の既定値を採用 |
| Claude Code | 2.1.345 | `claude-opus-5-5` | `high` | `--model` と `--effort` の受付を確認。初期化イベントで `opus` の解決名と effort の有効化を観測 |

実測は認証なしの起動時挙動までです。認証済み推論での有効モデル・推論レベル、契約上の利用可否、課金、クォータ到達時の挙動は導入先の隔離環境で確認します。[一次実測ログ](https://github.com/crelua/agent-runner/issues/58#issuecomment-7901970588)

既定は計画レビュー・コードレビューで Claude、残りの工程で Codex です。各工程は `<工程>@codex` と `<工程>@claude` を明示指定でき、旧ラベル `agent:<cli>-<工程>` の selector も保持します。共有する投入枠は全定義・全入口を通じて高々1件です。

既存パスの `codex.json` と `claude.json` は agent 別の生成物です。リポジトリルートで編集元から再生成し、バイト一致を確認します。

```sh
for agent in codex claude; do
  go run ./tools/profilegen/cmd/profilegen generate -config examples/jobs/profiles.json -agent "$agent" > "examples/jobs/$agent.json"
  go run ./tools/profilegen/cmd/profilegen check -config examples/jobs/profiles.json -agent "$agent" -file "examples/jobs/$agent.json"
done
```
