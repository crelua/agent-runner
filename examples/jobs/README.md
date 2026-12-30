# 公式ジョブプロファイル

`profiles.json` は配布サンプルの編集元です。各 CLI の工程別定義に実行ファイル、権限、環境、期限、stdin を持たせ、プロファイルに固定のモデル・推論レベル引数を持たせます。

| CLI | 調査時のバージョン | モデル | 推論レベル | 一次実測の範囲 |
| --- | --- | --- | --- | --- |
| Codex CLI | 0.174.0 | `gpt-6.2-sol` | `high` | 起動ヘッダーで `-m` と `-c model_reasoning_effort=high` による値の反映を確認。モデル名は調査環境の既定値を採用 |
| Claude Code | 2.1.345 | `claude-opus-5-5` | `high` | `--model` と `--effort` の受付を確認。初期化イベントで `opus` の解決名と effort の有効化を観測 |
| GitHub Copilot CLI | 1.0.129 | `gpt-6.2-sol` | `medium` | Linux で認証なし起動・ループバックモック 7 工程の境界とオフライン Go/lint・次件分離を観測。macOS 27.2.1 で最小権限 fine-grained PAT（`Copilot Requests: Read-only`）による `gpt-6.2-sol`/`medium` 実推論・`apply_patch`・Seatbelt 書込拒否を確認 |

Codex と Claude の実測は認証なしの起動時挙動まで、Copilot は Linux モック 7 工程と macOS での実認証 1 工程（`integration-test`）までです。いずれも、全工程を通した実認証推論での有効モデル・推論レベル、契約上の利用可否、課金、クォータ到達時の挙動は導入先の隔離環境で確認します。一次実測ログ: [Codex・Claude](https://github.com/crelua/agent-runner/issues/58#issuecomment-7901970588)、[Copilot](https://github.com/crelua/agent-runner/issues/73#issuecomment-7909470250)、[Copilot の配布定義と管理設定の組合せ](https://github.com/crelua/agent-runner/pull/81#issuecomment-7933548928)、[Copilot の macOS 実認証・Seatbelt 確認](https://github.com/crelua/agent-runner/issues/85#issuecomment-7936422575)

既定は計画レビュー・コードレビューで Claude、残りの工程で Codex です。各工程は `<工程>@codex`、`<工程>@claude`、`<工程>@copilot` を明示指定できます。実装とコードレビューでは、サブスクリプション／専用ログインで動かす次の 4 つの selector も明示指定できます（詳細は [運用ガイド §4.11](../../docs/usage.md#411-サブスクリプション専用ログイン定義claude-subcodex-subの導入と自己確認)）。

- `implementation@claude-sub` / `code-review@claude-sub`（[下記](#サブスクリプション用の-claude-code-定義claude-sub)）
- `implementation@codex-sub` / `code-review@codex-sub`（[下記](#codex-の専用-chatgpt-ログインを使う定義)）

旧ラベル `agent:<cli>-<工程>` の selector は Codex と Claude だけが保持し、Copilot、`claude-sub`、`codex-sub` にはありません。共有する投入枠は全定義・全入口を通じて高々1件です。

`codex.json`、`claude.json`、`copilot.json`、`claude-sub.json`、`codex-sub.json` は agent 別の生成物です。リポジトリルートで編集元から再生成し、バイト一致を確認します。

```sh
for agent in codex claude copilot claude-sub codex-sub; do
  go run ./tools/profilegen/cmd/profilegen generate -config examples/jobs/profiles.json -agent "$agent" > "examples/jobs/$agent.json"
  go run ./tools/profilegen/cmd/profilegen check -config examples/jobs/profiles.json -agent "$agent" -file "examples/jobs/$agent.json"
done
```

## Codex の専用 ChatGPT ログインを使う定義

`implementation@codex-sub` と `code-review@codex-sub` は、専用環境で手動起動する macOS の `serve` 用です。導入を上から順に進める場合は [運用ガイド §4.11](../../docs/usage.md#411-サブスクリプション専用ログイン定義claude-subcodex-subの導入と自己確認) を参照し、あわせて [管理設定例](codex-sub-settings/README.md) の導入前提と [結果 v1 の受領契約](result-v1/README.md) を確認してください。

- CLI 実体の絶対パス（`/ABSOLUTE/PATH/TO/codex-sub`）を指定し、専用の `HOME` と `CODEX_HOME` で新しく ChatGPT ログインを行います（普段の認証ファイルはコピーしません）。
- 制限の確認では、利用枠を使わない項目（`profilegen check`、無認証・模擬環境の負例、hook/MCP 抑止）とモデル実行が必要な項目を分け、初回導入で利用枠を使う確認は `claude-sub` と合わせて合計 3 件（Codex 1 件・Claude 2 件）を上限とします。定義や管理設定の変更後に利用枠を使う再確認は、件数と目的を別に示して承認を得ます。確認用コマンド自体が起動しなかった場合を遮断の成功と数えません。

## 出力の伏せ字（`envRedact`）

`profiles.json` では、`envAllow` で API キーやトークンを子プロセスへ渡している定義だけに `envRedact` を指定し、標準出力・標準エラーのログに元の値が残らないようにしています。

- **Claude Code（7 定義）**: `envRedact` に `ANTHROPIC_API_KEY` を指定しています。
- **GitHub Copilot CLI（7 定義）**: `envRedact` に `COPILOT_GITHUB_TOKEN` を指定しています（`--secret-env-vars=COPILOT_GITHUB_TOKEN` はそのまま維持しています）。
- **サブスクリプション用の Claude Code（2 定義）**: `envRedact` に `CLAUDE_CODE_OAUTH_TOKEN` を指定しています。伏せ字はジョブログだけに働き、結果ファイルには及びません。
- **Codex CLI（既存 7 定義、専用 2 定義）**: `envAllow` で秘密情報を渡していないため、`envRedact` は指定していません。

伏せ字は保険であり、形が変わった値や途中で切れた値はログに残り得るため、ジョブログを外部へ出さない運用は引き続き維持します。

## サブスクリプション用の Claude Code 定義（`claude-sub`）

`claude-sub-implementation` と `claude-sub-code-review` は、API キーの代わりに `CLAUDE_CODE_OAUTH_TOKEN` を使い、[結果 v1](result-v1/README.md) を固定ファイルへ出します。モデルは両工程とも `claude-opus-5-6` です。対象は macOS で手動起動した `serve` に限ります。Linux では同じ読取制限の成立を確認していないため、未対応です。導入先での制限の実効性は未確認のため、確認できるまで有効にしません。使わない場合は、2 工程の `allow` の `claude-sub` と `profiles.claude-sub`・`agents.claude-sub` を正本から取り除きます。順を追った導入と自己確認の手順は [運用ガイド §4.11](../../docs/usage.md#411-サブスクリプション専用ログイン定義claude-subcodex-subの導入と自己確認) を参照してください。

`serve` は [ラッパー `claude-sub-exec.sh`](claude-sub/claude-sub-exec.sh) を直接起動します。ラッパーはトークンと配置を確かめ、stdout だけを結果ファイルへ向けて `exec` で Claude Code に置き換わります。次のマーカーを絶対実パスに置き換えます。正本とラッパーで共通のマーカーには同じ値を使います。

| マーカー | 置換先と準備 |
| --- | --- |
| `/ABSOLUTE/PATH/TO/claude-sub-exec` | 管理者が保護した `$AR_PREFIX/libexec/claude-sub-exec.sh`。`/ABSOLUTE/PATH/TO/claude` より先に置換する |
| `/ABSOLUTE/PATH/TO/claude` | Claude Code の実行ファイル（ラッパー内） |
| `/ABSOLUTE/PATH/TO/AGENT-RUNNER-CLAUDE-SUB-HOME` | この定義専用の HOME（ラッパー内）。空の `.claude/` を用意し、ログインしない。API キー用の定義や普段の HOME と共有しない |
| `/ABSOLUTE/PATH/TO/AGENT-RUNNER-SLOT` | 投入枠。`assignment/` に加え、予約ごとに空の実ディレクトリ `output/`（結果）と `cli-tmp/`（CLI 自身の一時領域）を用意する。実装では空の `tmp/` も用意する |
| `/ABSOLUTE/PATH/TO/USER-HOME` | 利用者の普段の HOME（読書き拒否）。専用 HOME 下では `~` が専用 HOME を指すため省略不可（未指定時は普段のホームとキーチェーンを読み取れた実測あり） |
| `/ABSOLUTE/PATH/TO/AGENT-RUNNER-HOME` | `serve` のトークン・DB・ログを置く管理ディレクトリ（読書き拒否） |
| `/ABSOLUTE/PATH/TO/CODEX-SUB-HOME` | Codex 専用の `HOME`。Claude 単独でも空の実ディレクトリ（0700）を確保し、後から Codex を導入するときも同じ値を使う |
| `/ABSOLUTE/PATH/TO/CODEX-SUB-CODEX-HOME` | Codex 専用の `CODEX_HOME`。Claude 単独でも空の実ディレクトリ（0700）を確保し、後から Codex を導入するときも同じ値を使う |
| `/ABSOLUTE/PATH/TO/GIT-COMMON-DIR` | 割当 Worktree の共通 Git ディレクトリ（読取のみ）。`git rev-parse --git-common-dir` の実パス |

Codex の 2 つの専用ホームは、`claude-sub` の両工程の拒否規則、Codex のログイン、`config.toml`、`serve` で一致させます。Claude 単独で必要なのは空のディレクトリだけです。後からいずれかの CLI を追加するときは `AR_SUB_PROFILES` を `both` に変更し、両方の定義を再生成して運用ガイドの置換・値確認をやり直します。

`WORKTREES` と `AGENT-RUNNER-TRUSTED` は既存の定義と同じです。`WORKTREES` はラッパー内の `worktrees` にも同じ実パスを入れます。定義の `--settings` にある `@AGENT-RUNNER-ASSIGNED-WORKTREE@` は導入時に置換しません。ラッパーが起動のたびに、作業ディレクトリが `WORKTREES` 直下の `issue-<先頭ゼロなしの正の整数>`（リンクでない実ディレクトリ）であることを確かめ、その実パスをこの 1 か所に入れます（Bash から読めるのは割当 Worktree だけで、他の Worktree は読めません）。合わない場合や差込位置が 1 か所でない場合は、CLI を起動せずに失敗します。拒否規則は許可より優先されるため、Worktree、投入枠、共通 Git ディレクトリ、CLI と開発ツールは、普段の HOME、`serve` の管理ディレクトリ、`/tmp`、`/var/tmp` の外に置きます。共通 Git ディレクトリは Worktree 群の外に置きます。

失敗時は判定を受領せず、次の診断で認証の問題を識別します。

| 状態 | 終端 | 診断の場所 |
| --- | --- | --- |
| トークンが未設定・空、または専用 HOME に保存済みログインがある | `failed`・`nonzero_exit` | ジョブログの `claude-sub launch: authentication: ...`。CLI は起動しない |
| トークンが拒否された | `failed`・`nonzero_exit` | 結果ファイルの `is_error=true` と `api_error_status=401`。`subtype` は `success` になり得る |
| 配置の不備（作業ディレクトリが割当 Worktree でない場合、差込位置が 1 か所でない場合を含む） | `failed`・`nonzero_exit` | ジョブログの `claude-sub launch: ...` |

`/tmp` への書込を拒否しているため、ジョブ内の Bash は成功しても終了コード 1 と作業ディレクトリ追跡ファイル（`/tmp/claude-<UID>/cwd-*`）の書込拒否の表示を返します。固定指示は、この表示だけで必要な出力がそろう場合に限り成功とみなします。lint は `golangci-lint run --allow-parallel-runners ./...` を使います。

結果ファイルがない場合や、これらに当てはまらない失敗では、認証が原因と断定しません。結果ファイルは生成内容を含むため、そのまま共有しません。

## GitHub Copilot CLI の導入前提

`copilot-*` は、[運用ガイド §12](../../docs/usage.md#12-導入先で確認する事項未検証事項) の Copilot の項目を導入先で確認するまで有効にしません。導入先の契約・課金条件や全 7 工程を通した実認証・OS 隔離は導入環境ごとに確認が必要です。導入しない場合や確認できない場合は、[§4.2](../../docs/usage.md#42-導入先の正本を準備する) に従って正本から取り除きます。手順と照合項目の詳細は [§4.9](../../docs/usage.md#49-github-copilot-cli-の導入前提) にあります。

- **実体**: 版 `1.0.129` のネイティブ実行ファイルを絶対パスで指定します。npm の `copilot` コマンドは Node.js のローダーなので使いません。
- **認証**: `COPILOT_GITHUB_TOKEN` に最小権限の fine-grained PAT を設定し、フォアグラウンド起動だけで使います。配布の LaunchAgent では有効にしません。
- **管理設定**: 予約した具体 type に対応する [`settings.json` テンプレート](copilot-settings/README.md) を、`serve` の停止中に絶対実パスへ展開し、管理者が保護した `COPILOT_HOME/settings.json` に置きます。工程・`env`・方針・保護のどれかが一致しない、または確認できない場合は、配備と投入を保留します。`$` や glob メタ文字を含むパスも配備を保留します。
- **読取範囲**: 全 7 工程が、対象リポジトリの Git 履歴全体と `AR_TRUSTED` を読めます。書込みはできません。投入前に、Git 共通ディレクトリ内の `config` に認証情報がないことを照合します。
- **許可規則の粒度**: `shell(<cmd>:*)` は第 1 サブコマンドまでしか区別しません。固定コマンドへの限定は指示によるもので、実効範囲はサンドボックスと OS の権限で抑えます。
- **初期化**: ジョブごとに `COPILOT_HOME` の履歴・索引（`session-store.db*`）・設定・ロック・ログ、キャッシュ、専用 tmp、CLI のセッション一時領域（Linux では `/tmp/copilot-*`、macOS では `/private/tmp/copilot-*` 相当）を [§8.7](../../docs/usage.md#87-copilot-のジョブで加える手順) の順で初期化します。共有の `TMPDIR` は渡しません。

レビュー工程の既定だけを Copilot に切り替える構成例は [§4.1](../../docs/usage.md#41-正本生成物セレクター) にあります。

agy（Google Antigravity CLI）は配布対象に含めていません。ワークスペースの MCP 定義が無条件に起動し、`--sandbox` で通信や環境変数を遮断できないためです。根拠は [事前調査 #73](https://github.com/crelua/agent-runner/issues/73) と [除外の承認記録](https://github.com/crelua/agent-runner/issues/73#issuecomment-7910794897) にあります。
