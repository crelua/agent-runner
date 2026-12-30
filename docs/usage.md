# agent-runner 導入・運用ガイド

本書は、`agent-runner` を空の環境からビルドし、起動・投入・照会・取消・停止・復旧まで操作するための手順書である。対象読者は、採用先で `agent-runner` を動かす利用者と、OS・GitHub の設定を担当する管理者である。

- 設計の背景は [docs/architecture.md](architecture.md)、受容済みのリスクは [docs/security-risk-register.md](security-risk-register.md) を参照する。
- 本書の手順は配布物（`examples/`）と現行の実装に合わせてある。配布物を変更した場合は本書も同時に見直す。
- 本書が示すのは技術的な手順である。実環境で採用するか、各定義を有効にするかは人間が判断する（[§12](#12-導入先で確認する事項未検証事項)）。

## 目次

1. [前提と信頼境界](#1-前提と信頼境界)
2. [ビルド](#2-ビルド)
3. [配置の全体像とトークンの生成](#3-配置の全体像とトークンの生成)
4. [プロファイル設定とジョブ定義の準備](#4-プロファイル設定とジョブ定義の準備)
5. [起動・停止（フォアグラウンド）](#5-起動停止フォアグラウンド)
6. [API と submit の操作](#6-api-と-submit-の操作)
7. [GitHub Actions からの投入（2 つの入口）](#7-github-actions-からの投入2-つの入口)
8. [投入枠と呼出元の受領（1 件専有の運用）](#8-投入枠と呼出元の受領1-件専有の運用)
9. [macOS launchd で常駐させる](#9-macos-launchd-で常駐させる)
10. [運用上の必須事項（REQ-0002 からの引き継ぎ 4 点）](#10-運用上の必須事項req-0002-からの引き継ぎ-4-点)
11. [更新・再起動・復旧](#11-更新再起動復旧)
12. [導入先で確認する事項（未検証事項）](#12-導入先で確認する事項未検証事項)

---

## 1. 前提と信頼境界

- **対象 OS**: macOS と Linux。Windows は対象外（`REQ-0002-RISK-05`）。
- **単一の信頼ユーザー**: `serve`、self-hosted runner、ジョブの CLI は同じホスト・同じ OS ユーザー（以下「サービス UID」）で動かす。同じ UID による改ざんや OS 基盤の差し替えは信頼境界の外である。
- **ループバック限定**: `serve` は `127.0.0.1` だけで待ち受ける。すべての API に Bearer トークンが必要である。
- **常駐・再起動・ログ保存は OS に任せる**: `agent-runner` は自分でデーモン化せず、ログもファイルに保存しない。`launchd`・`systemd`・端末などの親が担当する。
- **1 DB に 1 インスタンス**: 同じデータディレクトリを複数の `serve` で開かない（`REQ-0001-RISK-02`）。
- **秘密の扱い**: トークンや API キーを、コマンドライン引数・URL・plist・リポジトリ・ログ・標準出力に置かない。本書の手順はすべて、ファイルから読んで環境変数に入れる形にしている。

## 2. ビルド

必要なもの: Go `1.27.5`（`go.mod` の `toolchain` と同じ）、Git。外部の C ツールチェーンは不要である。

```bash
git clone https://github.com/crelua/agent-runner.git
```

```bash
cd agent-runner && CGO_ENABLED=0 go build -trimpath -o ./agent-runner ./cmd/agent-runner
```

生成した `agent-runner` が、`serve`（常駐サービス）と `submit`（投入クライアント）の両方を持つ単一バイナリである。開発者向けの品質検証は [.agents/project.md](../.agents/project.md) §3.2 を参照する。

## 3. 配置の全体像とトークンの生成

### 3.1 配置例

本書では次の名前でパスを表す。実際のパスは導入先で決める。パスには英数字と `. _ - /` だけを使う。空白・`"`・`\`・`|`・`&` を含むパスは、JSON・固定コマンド・置換手順で壊れるため使わない。シンボリックリンクを含めない実パスにする。

| 名前 | 例 | 所有者・権限 | 内容 |
|---|---|---|---|
| `AR_PREFIX` | `/opt/agent-runner` | 管理者所有、サービス UID は書込不可 | `bin/agent-runner`、`libexec/agent-runner-authorize.sh`、`libexec/agent-runner-serve.sh`、`etc/jobs.json`、`etc/routes.tsv` |
| `AR_HOME` | サービス UID 専用の管理ディレクトリ | サービス UID、`0700` | `private/token`、`data/`、`logs/` |
| `AR_CLI_HOME` | CLI 専用の HOME | サービス UID | ジョブの CLI に渡す `HOME`。私用の HOME と分ける |
| `CODEX_HOME` | CLI 専用（Codex） | 管理者が保護 | Codex の `config.toml` と CLI 認証（[§4.5](#45-codex-cli-の導入前提)） |
| `COPILOT_HOME`・`COPILOT_CACHE_HOME` | CLI 専用（Copilot） | 実行時の状態はサービス UID、`settings.json` は管理者が保護 | Copilot の工程別 `settings.json`・セッション履歴と、キャッシュ（[§4.9](#49-github-copilot-cli-の導入前提)） |
| `AR_WORKTREES` | 対象リポジトリ専用の Worktree 置き場 | サービス UID | 定義の `baseDir`。直下に `issue-<番号>` の Worktree を人間が事前に用意する |
| `AR_SLOT` | 投入枠のルート | 呼出元が管理 | `assignment/`（読取専用の割当資料）と `tmp/`（実装・結合用の空の一時領域） |
| `AR_TRUSTED` | 信頼済みの読取専用ルート | 管理者所有 | `development-workflow/`（計画検証器）と `gomodcache/`。Copilot を Linux で使う場合は、隔離内から読めるツールの配置先にもなる（[§4.9](#49-github-copilot-cli-の導入前提)） |
| `AR_PATH` | 管理 PATH | 管理者所有のディレクトリだけ | ジョブの CLI に渡す `PATH`（[§4.6](#46-cli-の実体と管理-path)） |

管理者は配備用の正本・検証済み候補・旧版を保護した領域で管理する。正本、配備した `jobs.json`・`routes.tsv`・認可スクリプト・バイナリは、実体とすべての親ディレクトリの所有者、モード、ACL を確認し、サービス UID や Worktree・runner のジョブから書込みや置換ができないようにする。サービス UID には稼働に必要な読取・実行・ディレクトリ通過だけを許す（例として、ホスト側の設定ファイルは管理者所有の `0640`、`etc/` は `0750` とし、サービス UID が属する配備用グループには読取・通過を許す）。`baseDir`・`executable` とそれぞれの親ディレクトリは、他の OS ユーザーから書き込めないようにする（`REQ-0002-RISK-02`）。この書込分離を確認できない構成では投入を有効にしない。

### 3.2 トークンの生成と保護（引き継ぎ 2: 高エントロピートークン）

`serve` はトークンの長さや強さを検査しない（`REQ-0002-RISK-04`）。必ず 256 bit の乱数を使う。`examples/launchd/agent-runner-serve.sh` は「64 桁の 16 進 1 行（末尾の改行は 1 個まで）」だけを受け付けるため、次の形式で作る。

```bash
umask 077 && install -d -m 700 "$AR_HOME" "$AR_HOME/private"
```

```bash
openssl rand -hex 32 > "$AR_HOME/private/token.new" && mv "$AR_HOME/private/token.new" "$AR_HOME/private/token"
```

- ファイルはサービス UID 所有・モード `0600`・リンク数 1 の通常ファイルにする。直接の親ディレクトリはサービス UID 所有で、グループ・その他に書込権限を与えない（推奨 `0700`）。
- 値を画面に表示しない。`cat` や `echo` で確かめない。シェル履歴に値を残さない。
- 読み込むときは、シェルの組込みコマンドでファイルから環境変数に入れる（[§6.1](#61-シェルでトークンを扱う)）。

**ローテーション**: 投入枠を閉じ（[§8](#8-投入枠と呼出元の受領1-件専有の運用)）、上の 2 行で新しい値に置き換え、GitHub の Secret を更新し（[§7.3](#73-リポジトリ変数と-secret)）、`serve` を再起動する。古い値は再起動の時点で無効になる。

## 4. プロファイル設定とジョブ定義の準備

### 4.1 正本・生成物・セレクター

管理者は [配布設定 `examples/jobs/profiles.json`](../examples/jobs/profiles.json) を保護領域へコピーし、導入先の編集正本とする。JSON の `version` は `1`。工程は `pre-investigation`、`implementation-planning`、`plan-review`、`implementation`、`code-review`、`integration-test`、`security-audit` の 7 つである。

| 正本の項目 | 記入する内容 |
|---|---|
| `agents[agent].stages[工程]` | CLI 実体の絶対パス `executable`、Worktree の親 `baseDir`、固定引数の前後 `argsBefore`・`argsAfter`、環境許可 `envAllow`、ジョブログで伏せる環境変数 `envRedact`（任意。[§4.10](#410-ジョブログに残さない値を指定するenvredact)）、期限 `timeoutSeconds`、固定指示 `stdinTemplate`。同一 CLI・工程のプロファイルで共用する |
| `profiles[profile]` | 参照先の `agent` と、モデル・推論レベル等の固定引数配列 `args`。実行ファイル・権限・期限は工程ベースで管理する |
| `routes[工程]` | `default` は既定プロファイル、`allow` はプロファイル名から具体的なジョブ種別（type）への対応、任意の `legacy` は旧セレクターから許可済みプロファイルへの対応 |

各 `default` を同じ工程の `allow` に含め、許可する組ごとに参照先 CLI の工程ベースを用意する。異なる許可組には異なる具体 type を割り当てる。識別子は小文字 ASCII 英数字と区切りのハイフンを使い、公開ラベルは `agent:` を含めて 50 ASCII 文字以内にする。重複キー・未知フィールド・参照切れ・未使用の設定は生成時に拒否される。

生成器は `argsBefore`、`profile.args`、`argsAfter` の順に argv を組み立てる。`stdinTemplate` 内の `{{job_type}}` は生成時に具体 type に置換し、`{{issue_number}}` は投入時まで残す。配布サンプルで投入できるパラメータは `issue_number` だけで、番号は stdin に入り、作業ディレクトリは `baseDir` 直下の既存 Worktree `issue-<番号>` になる。期限は読取 5 工程が 900 秒、実装が 3600 秒、結合テストが 1800 秒である。

| ファイル | 使い方 |
|---|---|
| `profiles.json` | 管理者の編集正本 |
| `jobs.json` | 全許可組を含む統合生成物。`serve` が `AGENT_RUNNER_CONFIG` から 1 ファイルだけ読む |
| `routes.tsv` | 同じ正本から生成する Actions 用認可表。1 行につきセレクター、タブ、具体 type、LF。固定配備先は `/opt/agent-runner/etc/routes.tsv` |
| `examples/jobs/{claude,codex,copilot,claude-sub,codex-sub}.json` | agent 別の生成投影（`claude.json`・`codex.json` は旧配布パスを維持）。`-agent <name>` で得られる jobs のみのサンプル。単体利用でも導入先の正本から生成する。Actions と組み合わせるときは使用する CLI だけを正本に残し、統合生成で jobs と認可表を対にする |

**静的クロス構成の例**。配布設定では実装の既定が Codex、計画レビューとコードレビューの既定が Claude、その他の工程の既定が Codex である。Copilot は 7 工程とも明示指定（`工程@copilot`）だけを許可し、既定と旧名には登録していない。加えて、`implementation` と `code-review` では、サブスクリプション／専用ログインで動かす `implementation@claude-sub`・`code-review@claude-sub`・`implementation@codex-sub`・`code-review@codex-sub`（[§4.11](#411-サブスクリプション専用ログイン定義claude-subcodex-subの導入と自己確認)）も明示指定できる。3 つの通常 CLI を許可しているので、次の入力が同じ表で解決される。

| セレクター | 選ばれる具体 type |
|---|---|
| `implementation` | `codex-implementation` |
| `code-review` | `claude-code-review` |
| `implementation@claude` | `claude-implementation` |
| `code-review@copilot` | `copilot-code-review` |
| `codex-code-review`（旧名） | `codex-code-review` |

**レビュー工程の既定だけを Copilot にする例**。[§12](#12-導入先で確認する事項未検証事項) の確認を終えた導入先では、正本の `routes.code-review.default` を `claude` から `copilot` に変える。編集はこの 1 か所だけで、§4.3 で生成した認可表の差分は次の 1 行になる。`jobs.json` は変わらない。

| セレクター | 変更前 | 変更後 |
|---|---|---|
| `code-review` | `claude-code-review` | `copilot-code-review` |

計画レビューを含む他工程の既定、`code-review@claude` などの明示指定、旧名は変わらない。差分がこの 1 行以外に及ぶ候補は配備しない。元に戻すときは `default` を `claude` に戻して再生成する。変更も復旧も [§11.1](#111-設定の更新と-req-0003-からの移行) の手順で切り替える。

### 4.2 導入先の正本を準備する

管理者は正本のパスマーカーを実パスに置き換える。`executable`・`baseDir` に加えて `argsBefore`・`argsAfter` 内のパス（設定 JSON・許可規則を含む）と `stdinTemplate` も対象である。ファイル全体を検索して置換漏れがないことを確認する。

| マーカー | 置換先 |
|---|---|
| `/ABSOLUTE/PATH/TO/claude` | Claude Code の実行ファイル |
| `/ABSOLUTE/PATH/TO/codex` | Codex CLI の実行ファイル |
| `/ABSOLUTE/PATH/TO/copilot` | GitHub Copilot CLI のネイティブ実行ファイル（[§4.9](#49-github-copilot-cli-の導入前提)） |
| `/ABSOLUTE/PATH/TO/WORKTREES` | `AR_WORKTREES` |
| `/ABSOLUTE/PATH/TO/AGENT-RUNNER-SLOT` | `AR_SLOT` |
| `/ABSOLUTE/PATH/TO/AGENT-RUNNER-TRUSTED` | `AR_TRUSTED` |

一部の CLI だけを導入する場合は、各工程の `default` を利用するプロファイルにそろえ、利用しない `allow`・`legacy` の項目、そのプロファイルと agent を正本から取り除く。工程の一部だけを配備する場合も、許可組から到達しない工程ベースと未使用のプロファイル・agent を取り除く。CLI の版・固定引数・認証・権限の前提は [配布プロファイルの実測範囲](../examples/jobs/README.md) と §4.4〜§4.7・§4.9・§4.11 を確認する。`claude-sub`・`codex-sub` を導入しない場合は、`implementation` と `code-review` の `allow` から該当項目を除き、`profiles` と `agents` の対応定義を取り除く。

**Copilot を導入しない・有効化を保留する場合**は、次の順で取り除く。

1. **既定を戻す（全除去・部分除去に共通）**: 取り除く工程のうち、`default` が `copilot` のものを、`allow` に残す別のプロファイルへ戻す（配布時の `code-review` なら `claude`）。Copilot を参照する `legacy` を独自に加えていた場合は、その項目も取り除く。
2. **参照と定義を取り除く**:
   - 全工程から除く場合は、全工程の `allow` の `copilot` と、`profiles.copilot`・`agents.copilot` を取り除く。
   - 工程の一部だけを除く場合は、その工程の `allow` の `copilot` と `agents.copilot.stages[工程]` を対で取り除く。

該当する編集が欠けた正本は、生成時に拒否される。配布時の既定と旧名を維持している場合は、どちらも Copilot を参照していないため、手順 2 以外の編集は要らない。この場合に全工程から除くと、生成される認可表と定義は、Copilot を追加する前の配布設定から同じパスで生成したものと一致する。

### 4.3 非稼働の場所で生成・照合する

配備と同じ版のリポジトリルートで管理者が実行する。`PROFILE_CONFIG` は置換済み正本の絶対パス、`PROFILE_CANDIDATE` は保護した非稼働領域の配下にある未作成の絶対パスとする。生成器を稼働パスに向けない。

```bash
go run ./tools/profilegen/cmd/profilegen generate -config "$PROFILE_CONFIG" -dir "$PROFILE_CANDIDATE" &&
  go run ./tools/profilegen/cmd/profilegen check -config "$PROFILE_CONFIG" -dir "$PROFILE_CANDIDATE"
```

両方が終了コード 0 のときに候補として扱う。`check` は正本から再生成した `jobs.json` と `routes.tsv` の両方をバイト比較する。候補の具体 type・固定 argv と、認可表の既定・明示・旧名の行が意図した対応になっていることも確認する。配布ファイルを変更する場合の agent 別投影の生成・照合コマンドは [配布設定の README](../examples/jobs/README.md) にある。マーカーが残る場合や照合に失敗した場合は正本を直し、新しい候補ディレクトリに再生成する。配備は [§11.1](#111-設定の更新と-req-0003-からの移行) の手順で行う。`serve` は起動時に定義を検証し、不正な定義では `startup_failed`（`reason: invalid_job_definitions`）で終了する。

### 4.4 Claude Code の導入前提

- `claude.json` は Claude Code `2.1.345` で確認した固定 argv を使う。`-p --bare --restricted --strict-mcp-config --disable-slash-commands --no-session-persistence --permission-mode dontAsk --permission-prompts none` に加え、工程ごとの `--tools`・`--allowedTools`・`--settings`（サンドボックスと環境）を固定している。
- `envAllow` は `HOME`・`PATH`・`ANTHROPIC_API_KEY`。ジョブの子プロセスはこの 3 つだけを `serve` の環境から受け取る。そのため **`serve` を起動する環境に、`HOME=$AR_CLI_HOME`・`PATH=$AR_PATH`・モデル認証用の `ANTHROPIC_API_KEY` を設定する**。
- `envRedact` に `ANTHROPIC_API_KEY` を指定しており、ジョブログではこの値を伏せる（[§4.10](#410-ジョブログに残さない値を指定するenvredact)）。
- `--settings` の `env` に `CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1` を固定しており、Bash とその子（`go test` が実行するテストを含む）から認証情報を除く。この効果とサンドボックスによる隔離は Linux（bubblewrap）で観測済みである。**macOS では未観測**であり、導入先で確認できない場合は `claude-*` を有効にしない（[§12](#12-導入先で確認する事項未検証事項)）。
- Linux では `bwrap`（bubblewrap）と `socat` がサービス UID の管理 PATH から解決できること。ないと CLI が起動を拒否するか、Bash が使えない（安全側に失敗する）。
- `implementation` と `integration-test` は Go のキャッシュと一時ファイルを `AR_SLOT/tmp` 配下に、モジュールを `AR_TRUSTED/gomodcache`（読取専用）に固定し、`GOPROXY=off`・`GOTOOLCHAIN=local`・`GOFLAGS=-mod=readonly`・`GOTELEMETRY=off` で動く。承認済みのモジュールキャッシュを事前に用意する。
- `--bare` では Grep・Glob・Write ツールが提供されない。検索は限定 Bash の読取専用コマンド、新規作成は Edit で行う。
- `implementation` では、リポジトリ由来の処理（`go test` など）がサンドボックス上で割当 Worktree 内の `.git`（Worktree ではポインタファイル）に書き込める。Git 管理情報は OS の権限で保護し、呼出元が受領時に差分を検査する。

### 4.5 Codex CLI の導入前提

- `codex.json` の argv は全 7 定義で `--ask-for-approval never exec --sandbox <MODE> -`。MODE は読取 5 工程が `read-only`、`implementation` と `integration-test` が `workspace-write`。
- `envAllow` は `HOME`・`CODEX_HOME`・`PATH`。`serve` を起動する環境に、CLI 専用の `HOME`・`CODEX_HOME`・管理 PATH を設定する。モデル認証は `CODEX_HOME` の CLI 認証を使う。
- 管理者が `CODEX_HOME/config.toml` を用意し、サービス UID から書き換えられないように保護する。固定指示が前提にしている内容は次のとおりである（`AR_SLOT` は実パスに置き換える）。

```toml
[sandbox_workspace_write]
writable_roots = ["AR_SLOT/tmp"]
exclude_tmpdir_env_var = true
exclude_slash_tmp = true
network_access = false

[shell_environment_policy.set]
TMPDIR = "AR_SLOT/tmp"
TMP = "AR_SLOT/tmp"
TEMP = "AR_SLOT/tmp"
GOTMPDIR = "AR_SLOT/tmp"
GOCACHE = "AR_SLOT/tmp/go-build"
GOLANGCI_LINT_CACHE = "AR_SLOT/tmp/golangci-lint"
XDG_CACHE_HOME = "AR_SLOT/tmp/cache"
# 以下は Claude 側（claude.json の --settings）と同じ値に揃えるための推奨設定。
GOMODCACHE = "AR_TRUSTED/gomodcache"
GOPROXY = "off"
GOTOOLCHAIN = "local"
GOFLAGS = "-mod=readonly"
GOTELEMETRY = "off"
```

- 追加の書込ルート、ユーザー・プロジェクト設定による上書き、Web 検索・MCP・未承認の hook は使わない。
- `sandbox` はファイルの書込範囲を制限するが、コマンド名の許可リストではない。厳密にコマンドを限定する必要がある操作は、管理下のツール実行ポリシーで固定呼出しに絞る。実効制限を確認できないコマンドは、ジョブに任せず呼出元が実行する。
- `read-only` のサンドボックスは読取を制限しない。`AR_SLOT/tmp` は全ジョブの開始前に空にしておく（[§8](#8-投入枠と呼出元の受領1-件専有の運用)）。

### 4.6 CLI の実体と管理 PATH

- 実行ファイルの実体を確認する（ネイティブバイナリかスクリプトか、スクリプトなら shebang のインタプリタ、シンボリックリンクならリンク先）。インタプリタも管理 PATH から解決できること。
- 管理 PATH には、管理者所有の信頼済み絶対ディレクトリだけを並べる。空の要素、相対パス、Worktree、サービス UID が書き込めるディレクトリを含めない。PATH は権限制御の代わりにはならない。
- サービス UID で、管理 PATH から次のコマンドが解決できることを確認する。

| 用途 | コマンド |
|---|---|
| 全工程 | `git`、`grep`・`cat`・`ls`・`sha256sum` などの読取用標準コマンド（Codex は `rg` も使う） |
| Linux の Claude | `bwrap`、`socat` |
| Linux の Copilot | `bwrap`（0.5.0 以上） |
| 計画の検証（plan-review・implementation-planning） | `python3`（`jsonschema` 4.x を導入済み。CI は 4.23.0） |
| 実装・結合 | Go `1.27.5`、`golangci-lint` `2.16.0`（Go 1.27.5 でビルド）。Copilot の cgo ビルドと `-race` には C ツールチェーンとヘッダーも要る |

- Copilot では、管理 PATH から解決できることに加えて、サンドボックスの内側から読めることが必要である。配置の条件は [§4.9](#49-github-copilot-cli-の導入前提) に示す。

- **計画検証器の配置**: `AR_TRUSTED/development-workflow/` に、基準 SHA の `tools/development-workflow/scripts/` と `tools/development-workflow/schemas/` を**ディレクトリ構成ごと**コピーする。`validate-plan.py` は自分の位置から `../schemas/plan.schema.json` を読むため、`scripts/` だけを置くと動かない。`claude-plan-review` は次の固定コマンドだけを許可し、`copilot-plan-review` も固定指示で同じコマンドを使う（許可規則の粒度は [§4.9](#49-github-copilot-cli-の導入前提)）。`python3 -I` はユーザーの site-packages を読まないため、`jsonschema` は管理 PATH 上の `python3` 自身の環境（システムまたは venv）に入れる。

```text
python3 -I AR_TRUSTED/development-workflow/scripts/validate-plan.py AR_SLOT/assignment/plan.json
```

- Codex の計画系 2 定義は検証器のパスを固定していない（「基準 SHA の管理済み validate-plan.py」）。Claude と同じ `AR_TRUSTED/development-workflow/scripts/validate-plan.py` に置き、割当資料の `preparedScope` に許可コマンドとして記載することを推奨する。

### 4.7 配布プロファイルの工程別の実効能力

ジョブは外部通信、GitHub の認証・登録・Push、Git 管理情報の変更を行わない（CLI 自身のモデル認証・推論の通信は別）。Issue・PR への登録、commit・Push・子 PR、オンラインの検証は、すべて呼出元が行う。

| 工程 | Claude（`--tools` と許可規則） | Codex | Copilot（`--available-tools` と許可規則） | 書込先 | ジョブ内で行うこと | 呼出元が行うこと |
|---|---|---|---|---|---|---|
| pre-investigation | Read,Bash（読取専用コマンドだけ） | read-only | view,bash（CLI が読取専用と判定するコマンド） | なし | 固定した git 差分・履歴と検索による参照調査 → 事前調査報告 | 外部一次資料・追加実測、調査 Issue への登録と読戻し |
| implementation-planning | Read,Bash（読取専用コマンドだけ） | read-only | view,bash（CLI が読取専用と判定するコマンド） | なし | 計画 JSON 案の作成。Claude と Copilot は検証器・SHA 計算が**未実施・呼出元へ**（`判定: ESCALATE`）。Codex は検証器を実行できる範囲で実行 | 原文の切り出し、検証と SHA-256 計算、旧版保全、計画 Issue への登録 |
| plan-review | Read,Bash＋検証器の固定コマンド | read-only | view,bash（CLI が読取専用と判定するコマンド）＋`shell(python3:*)` | なし | `plan.json` の SHA-256・revision 照合、検証器、依存・受入対応の確認 → レビュー報告 | 親 PR への排他的な登録と読戻し、人間判断 |
| implementation | Read,Edit,Bash＋`go list`/`go build`/`CGO_ENABLED=0 go build`/`go test -race`/`golangci-lint config verify`/`golangci-lint run`（すべて `./...` 固定） | workspace-write | view,bash,apply_patch＋`shell(go:*)`・`shell(golangci-lint:*)` | 割当 Worktree と `AR_SLOT/tmp` | 割当範囲の編集、オフラインで可能な検証 → 差分と実装報告案 | 差分の確認、commit・Push・子 PR、担当 Issue への登録、オンライン検証・CI |
| code-review | Read,Bash（読取専用コマンドだけ） | read-only | view,bash（CLI が読取専用と判定するコマンド） | なし | 固定 SHA 間の差分確認 → レビュー報告 | 不足する再ビルド・実機検証、子 PR への登録と読戻し |
| integration-test | Read,Edit,Bash＋`go list`/`go build`/`CGO_ENABLED=0 go build`/`go test -race`/`golangci-lint run`/`go test -race -overlay AR_SLOT/tmp/overlay.json ./...`。Edit は `AR_SLOT/tmp` だけ | workspace-write | view,bash,apply_patch＋`shell(go:*)`・`shell(golangci-lint:*)`。apply_patch は `AR_SLOT/tmp` だけ | `AR_SLOT/tmp` だけ（どの CLI でも、統合 SHA の製品ツリーと Git 管理情報は OS で読取専用にする） | 一時領域でのケース作成、ビルド・既存/結合テスト | 実 runner・実アカウント・OS 固有の確認、結合 Issue への登録、親 PR 集約、人間の受入 |
| security-audit | Read,Bash（読取専用コマンドだけ） | read-only | view,bash（CLI が読取専用と判定するコマンド） | なし | 公開面と権限の防御的な点検、読取専用の静的検査 → 監査報告 | 同じ SHA の `security.yml`（govulncheck）確認、報告の登録、是正の起票、人間判断 |

呼出元が投入前に割当資料へ用意する入力は、工程ごとに次のとおりである。

| 工程 | 入力（割当資料・Worktree） |
|---|---|
| pre-investigation | 要求、基準 SHA、既存設計、CI 証跡 |
| implementation-planning | 親要求、調査報告、人間承認、スキーマ、基準ソース |
| plan-review | 計画原文 `plan.json`、期待する SHA-256 と revision、要求・承認、旧指摘、基準/統合 SHA |
| implementation | 確定済みタスク、先行成果物、割当ブランチと開始 SHA |
| code-review | 子 PR の base/head SHA、対象タスク、既存試験と過去の指摘 |
| integration-test | 統合 SHA、確定計画、各子 PR の検証記録、受入条件 |
| security-audit | 基準 SHA、信頼境界、リスク台帳、前回監査、同じ SHA の検査証跡 |

**割当資料**: `AR_SLOT/assignment/assignment.json` を投入前に置き、ジョブから書き込めないようにする（読取専用）。必須項目は `reservationId`（予約＝実行 ID）・`jobType`・`issueNumber`・`workDir`・`targetSha`・`preparedScope` の 6 つ。ジョブは開始時にこれと実際の作業ディレクトリ・HEAD を照合し、欠落や不一致があれば内容を開かずに `判定: ESCALATE` で止まる。plan-review では同じディレクトリに `plan.json` を置く。

例（値は説明用）:

```json
{
  "reservationId": "r-20261218-001",
  "jobType": "codex-code-review",
  "issueNumber": "48",
  "workDir": "issue-48",
  "targetSha": "0123456789abcdef0123456789abcdef01234567",
  "preparedScope": "子PRのbase SHA、対象タスク、参照資料、許可コマンド、確認済みの実効分離の範囲"
}
```

### 4.8 モデルや別 CLI を追加する

**既存 CLI にモデルを追加する例**。同じ Codex のコードレビュー工程で推論量を変えたプロファイルを試す場合、正本の次の 2 か所を編集する。

1. `profiles.codex-medium` に `{"agent":"codex","args":["-m","gpt-6.2-sol","-c","model_reasoning_effort=medium"]}` を追加する。モデルを替える場合も承認済みの完全名と CLI の版が受理する推論レベルをここに固定する。
2. `routes.code-review.allow` に `"codex-medium": "codex-medium-code-review"` を加える。`code-review@codex-medium` で選べるようになり、`default` を変更しなければ既定は Claude のままである。

既存の工程ベースをそのまま使うため、実行パス・権限・環境許可・期限・固定指示の更新は不要である。

**別 CLI をコードレビューに追加する例**。管理者は `agents.reviewer.stages.code-review` を作り、検証した CLI の絶対実体・Worktree 親・前後の固定 argv・必要最小限の認証環境・期限・固定 stdin を §4.1 の項目で定義する。読取工程の書込・外部操作制限と、`{{job_type}}`・`{{issue_number}}` による割当照合を新 CLI でも成立させる。次に `profiles.reviewer-standard` にその agent と CLI 固有の固定モデル引数を登録し、`routes.code-review.allow` に `"reviewer-standard": "reviewer-code-review"` を追加する。明示入力は `code-review@reviewer-standard`。既定を差し替える場合は、検証後に `routes.code-review.default` を `reviewer-standard` にする。他工程へ広げる場合は該当する工程ベースと許可組を追加する。

どちらの変更も §4.3 で一式を生成・照合し、実行ファイル・固定 argv・認証と実効境界を隔離枠で確認してから §11.1 で切り替える。Actions の workflow や認可スクリプトに CLI 名・モデル名を追加する必要はない。

### 4.9 GitHub Copilot CLI の導入前提

`copilot-*` は、[§12](#12-導入先で確認する事項未検証事項) の Copilot の項目を導入先で確認するまで有効にしない。確認できない間は [§4.2](#42-導入先の正本を準備する) に従って正本から取り除く。

**実体と固定 argv**

- 対象は GitHub Copilot CLI `1.0.129` のネイティブ実行ファイルである。npm の `@github/copilot` が置く `copilot` は Node.js のローダーなので、`@github/copilot-<os>-<arch>` に含まれる実体を `executable` に絶対パスで指定し、`--version` で版を確かめる。
- 全 7 定義が `--sandbox --no-ask-user --no-auto-update --disallow-temp-dir --disable-builtin-mcps --sync-session=off --disable-client-telemetry --no-custom-instructions --secret-env-vars=COPILOT_GITHUB_TOKEN` を固定する。指示は stdin だけで渡す（`-p` を付けると stdin が読まれない）。セッションの再開、フォルダーの信頼登録、MCP の追加、全許可のオプションは使わない。
- モデル `gpt-6.2-sol`・推論レベル `medium` はサンプル値である。このモデルで提供される編集ツールは `apply_patch` で、`create`・`edit` は提供されない。モデルを替えるときは、提供される編集ツールも確認し直す。
- **`shell(<cmd>:*)` の粒度の制約**: 許可規則は第 1 サブコマンドまでしか区別しない。`shell(go:*)` は `go` の全サブコマンドを、`shell(python3:*)` は検証器以外の Python 実行も許す。固定コマンドへの限定は stdin の指示によるもので、強制ではない。実効範囲はサンドボックスと OS の権限で抑える。

**認証と環境**

- `envAllow` は `HOME`・`PATH`・`COPILOT_HOME`・`COPILOT_CACHE_HOME`・`COPILOT_DISABLE_LOGIN_SHELL_ENV`・`COPILOT_GITHUB_TOKEN` の 6 つ。`serve` を起動する環境にすべて設定する（[§5.2](#52-起動)）。未設定の変数はエラーにならず、子に渡らないだけなので、投入前に 6 つとも設定済みであることと、`COPILOT_DISABLE_LOGIN_SHELL_ENV` が `1` であることを照合する。
- `envRedact` に `COPILOT_GITHUB_TOKEN` を指定しており、ジョブログではこの値を伏せる（[§4.10](#410-ジョブログに残さない値を指定するenvredact)）。CLI 側の `--secret-env-vars` もそのまま使う。
- `COPILOT_GITHUB_TOKEN` には、権限を最小にした fine-grained PAT を使う。classic PAT（`ghp_`）は CLI が拒否する。macOS 実測では個人アカウントの Account permissions `Copilot Requests: Read-only` のみで認証と推論を確認済みだが、必要な権限の範囲は導入先の契約・組織ポリシーに応じて公式資料と実認証で確かめる。
- この認証は**フォアグラウンド起動だけ**で使う。配布の LaunchAgent には鍵を渡す手段がない（[§9.1](#91-配置)）。
- `TMPDIR` を `envAllow` や管理設定の `env` に加えない。渡した場所がサンドボックスから書込可になり、内容も残る。
- Go・lint の環境は管理設定の `env` が子に渡す。`envAllow` や argv には加えない。

**工程別の管理設定**

サンドボックスの方針は `COPILOT_HOME/settings.json` だけから供給する。[管理設定テンプレート](../examples/jobs/copilot-settings/README.md) を、予約した具体 type に応じて選ぶ。

| 具体 type | テンプレート | 読取専用 | 読書き | `env` |
|---|---|---|---|---|
| `copilot-pre-investigation`・`copilot-implementation-planning`・`copilot-plan-review`・`copilot-code-review`・`copilot-security-audit` | `read-only` | 割当 Worktree、`AR_SLOT/assignment`、`AR_TRUSTED`、Git 共通ディレクトリ | なし | なし |
| `copilot-implementation` | `implementation` | `AR_SLOT/assignment`、`AR_TRUSTED`、Git 共通ディレクトリ、`/usr/include` | 割当 Worktree（`.git` を除く）、`AR_SLOT/tmp` | Go の 8 項目 |
| `copilot-integration-test` | `integration-test` | 割当 Worktree、`AR_SLOT/assignment`、`AR_TRUSTED`、Git 共通ディレクトリ、`/usr/include` | `AR_SLOT/tmp` | Go の 8 項目 |

- 書込 2 工程の `apply_patch` の許可先は「読書き」の列と同じである。Git 管理情報、`AR_SLOT/assignment`、`AR_TRUSTED` への書込みは拒否する。結合では割当 Worktree への書込みも拒否する。
- Go の 8 項目は `GOCACHE=AR_SLOT/tmp/go-build`、`GOTMPDIR=AR_SLOT/tmp`、`GOLANGCI_LINT_CACHE=AR_SLOT/tmp/golangci-lint`、`GOMODCACHE=AR_TRUSTED/gomodcache`、`GOFLAGS=-mod=readonly`、`GOPROXY=off`、`GOTOOLCHAIN=local`、`GOTELEMETRY=off` である。
- **例外（CLI のセッション一時領域）**: CLI はセッションごとに一時領域（Linux で `/tmp/copilot-<uuid>/`、macOS で `/private/tmp/copilot-<uuid>/` 相当）を作る。ここは読取工程を含む全工程で書込可能で、終了後もホストに残り得る。回収は [§8.7](#87-copilot-のジョブで加える手順) で行う。
- サンドボックスが OS で隔離するのはシェルのコマンドだけである。組込みの `view`・`apply_patch` は CLI の権限判定に従うため、同じ境界を OS の所有者・モード・配置でも確保する。

**配備時の照合**

管理設定は割当 Worktree のパスを含むため、Copilot のジョブごとに展開と照合を行う。待機・実行中・未受領のジョブがなく、`serve` を停止した状態で、管理者が次を確かめる。**1 つでも不成立または確認不能なら、配備と投入を保留する。**

1. **工程の一致**: 予約した具体 type、割当資料の `jobType`、選んだテンプレートが上の表のとおり対応する。工程別の `env` と方針が、テンプレートを展開した期待値と一致する。設定の欠落や別工程の設定の残留は不一致として扱う。
2. **パスの展開**: `<…>` をすべて絶対実パスに置き換える。パスに `$` や glob メタ文字（`*`・`?`・`[` など）が含まれる場合は、エスケープで回避せず配備を保留する。CLI がパス項目の `$VAR` や glob を解釈するためである。[§3.1](#31-配置例) の文字制限を守り、次のコマンドの終了コードを確かめる。`1` なら該当なし、`0` なら該当ありで配備を保留する。`2` 以上はファイルの欠落や読取り失敗なので、出力が空でも確認不能として保留する。`[` は JSON の配列と区別できないため、パスの値を個別に見る。

   ```bash
   grep -n '[$*?<>]' "$COPILOT_HOME/settings.json"; echo "exit=$?"
   ```

3. **Git 共通ディレクトリ**: 割当 Worktree で次を実行し、出力の実パスが割当先リポジトリのものと一致することを確かめて `<git-common-dir>` に使う。親リポジトリの作業ツリーや他のリポジトリは許可しない。

   ```bash
   git -C "$AR_WORKTREES/issue-48" rev-parse --path-format=absolute --git-common-dir
   ```

4. **履歴の読取範囲**: 7 工程とも対象リポジトリの Git 履歴全体を読める。全履歴を読ませてよい割当だけを投入する。
5. **Git 設定の認証情報**: Git 共通ディレクトリ内の `config`（Worktree 別設定を使う場合は `config.worktree` も）に、リモート URL への埋込みや `http.<url>.extraheader` などの認証情報がないことを確かめる。認証情報がある場合と、ないことを確認できない場合は投入を保留する。記録には確認結果だけを残し、値を転記しない。
6. **書込みの保護**: Git 共通ディレクトリ・個別の gitdir・Worktree の `.git` ファイル、`AR_SLOT/assignment`、`AR_TRUSTED`、結合の割当 Worktree が、CLI と OS の両方で書込み・置換できない。許可先と拒否先のパスが重ならず、リンク経由でも保護先に届かない。Git 共通ディレクトリや結合の割当 Worktree をサービス UID とは別の管理者所有にした場合、ジョブ内の `git rev-parse HEAD` が `dubious ownership`（終了コード 128）で停止するため、対象 Worktree の絶対パスだけをシステム設定の `safe.directory`（例: `git config --system --add safe.directory "$AR_WORKTREES/issue-48"`、`*` は禁止）へ登録する（`--global` は CLI 専用 HOME が読取拒否されるため効かない）。
7. **設定の保護**: `settings.json` の内容、リンク先、全親ディレクトリの所有者・モード・ACL を確かめる。ファイルやリンク先を管理者所有にするだけでは、親が書込可のときに置換を防げない。
8. **ツールの可視性**: `allowDevToolAccess` は `false` のままにする。Linux の実測では、隔離内から `/usr/local` が見えず、そこに置いた Go と `python3` は動かなかった。Go・`golangci-lint`・`python3` は、システムの標準領域か `AR_TRUSTED` 配下に置く。`python3` は `-I` でも `jsonschema` 4.x を読めること、書込 2 工程は `/usr/include` のヘッダーと C ツールチェーンを使えることを、隔離内で確かめる。

`AR_TRUSTED` は管理者所有で、全 7 工程から読める。公開してよい承認済みの資材だけを置き、認証情報を含めない。計画レビューは [§4.6](#46-cli-の実体と管理-path) の固定配置の検証器とスキーマを共用し、このジョブだけが `--add-dir AR_TRUSTED` を持つ。

### 4.10 ジョブログに残さない値を指定する（`envRedact`）

ジョブに API キーなどを渡すときは、その環境変数の名前を `envRedact` に書く。子の標準出力と標準エラーに値がそのまま現れると、ジョブログには `[REDACTED]` と記録される。ジョブの起動やログの保存に失敗したときに `serve` のログへ出る `cause` でも、同じ値を伏せる。

```json
"envAllow": ["HOME", "PATH", "ANTHROPIC_API_KEY"],
"envRedact": ["ANTHROPIC_API_KEY"]
```

書くのは値ではなく名前である。正本 `profiles.json` の工程ベースに書き、[§4.3](#43-非稼働の場所で生成照合する) で生成し直す。配布設定では、Claude Code の 7 定義に `ANTHROPIC_API_KEY`、Copilot の 7 定義に `COPILOT_GITHUB_TOKEN` を指定している。Codex の定義は API キーを環境変数で渡さないため、指定していない。

| 書き方 | 動作 |
|---|---|
| 省略、または空の配列 | 何も伏せない |
| `envAllow` にない名前 | `serve` が起動しない。書き間違いに気付けるようにするためで、大文字と小文字も区別する |
| 同じ名前を 2 回 | `serve` が起動しない |
| 環境変数が未設定、または値が空 | その名前については何も伏せない。ジョブは実行される |
| 値が短い | 長さにかかわらず伏せる。無関係な文字まで `[REDACTED]` になってログが読みにくくなるため、短い値や、`HOME`・`PATH` のような秘密でない値は指定しない |

起動しないときは、`startup_failed`（`reason: invalid_job_definitions`）の `detail` に、種別・項目・理由が出る。

```text
jobdef: ジョブ定義が不正: 種別 "sample" の envRedact: envAllow にない環境変数名を含む
```

**伏せられない場合**: 伏せ字は、値がそのまま出てしまったときの保険である。次のものはログやファイルに残る。

- 形が変わった値（Base64 や URL エンコード、JSON のエスケープ、途中での改行、一部だけの表示など）
- 途中に別の出力が入り込んだ値。標準出力と標準エラーは 1 つのログにまとまるため、同時に書くと起こり得る
- 値の途中で出力が終わったとき、そこまでの部分
- ジョブが自分で書いたファイルの中の値。伏せるのは標準出力と標準エラーだけである
- agent-runner が知らない秘密。`CODEX_HOME` にある CLI の認証情報、ジョブが読んだファイルの中の鍵、`envRedact` に書いていない環境変数など

このため、`envRedact` を指定しても、ジョブログを Issue・PR などの外に出さない（[§8.4](#84-終了報告の受領)）。`[REDACTED]` が見つかったら、CLI やジョブが値を出力したということなので、出力した原因を調べる。終了報告や計画 JSON の中で伏せられると、SHA と長さの照合が合わなくなる。

**稼働中の環境に加えるとき**: [§11.1](#111-設定の更新と-req-0003-からの移行) の手順で、次の 2 点に注意する。

- `envRedact` を含む定義を、この項目に対応していない古い `agent-runner` に読ませると、`未知の項目がある` として起動しない。バイナリと定義を同じ世代で入れ替え、戻すときも一緒に戻す。
- `envRedact` に名前を加えたり変えたりすると、定義ダイジェストが変わる。入れ替える前に受け付けて待機していたジョブは、`failed`（`errorCode: definition_changed`）になる。待機中のジョブがないことを確かめてから入れ替える。省略と空の配列では、ダイジェストは変わらない。

### 4.11 サブスクリプション／専用ログイン定義（`claude-sub`・`codex-sub`）の導入と自己確認

`implementation` と `code-review` の 2 工程で、API キーの代わりにサブスクリプション／専用ログインと[結果 v1 の固定出力枠](../examples/jobs/result-v1/README.md)を使う 4 つの selector を導入する手順である。初めて導入する場合は、**この節を上から順に実行する**。

| selector | 具体 `jobType` | CLI・認証方式 | モデル・推論レベル |
|---|---|---|---|
| `implementation@claude-sub` | `claude-sub-implementation` | Claude Code `2.1.345`（`CLAUDE_CODE_OAUTH_TOKEN`） | `claude-opus-5-6` / `high` |
| `code-review@claude-sub` | `claude-sub-code-review` | Claude Code `2.1.345`（`CLAUDE_CODE_OAUTH_TOKEN`） | `claude-opus-5-6` / `high` |
| `implementation@codex-sub` | `codex-sub-implementation` | Codex CLI `0.174.0`（専用 ChatGPT ログイン） | `gpt-6.2-sol` / `high` |
| `code-review@codex-sub` | `codex-sub-code-review` | Codex CLI `0.174.0`（専用 ChatGPT ログイン） | `gpt-6.2-sol` / `high` |

**前提と制約**:
- **導入済み環境の更新・追加**: [§11.1](#111-設定の更新と-req-0003-からの移行) に従い、手順 2A・2B で稼働先のファイル（`claude-sub-exec.sh`、`config.toml`）を入れ替える前に、全投入入口を閉じ、既存ジョブを受領して旧 `serve` を停止する。手順 3 の配備と再確認が済むまで入口を開かない。
- **事前準備**: [§2](#2-ビルド)（バイナリ `agent-runner` のビルド）、[§3](#3-配置の全体像とトークンの生成)（配置先の準備と `serve` 用トークン `$AR_HOME/private/token` の生成）、[§5.2](#52-起動)（起動ラッパー `agent-runner-serve.sh` の配置と置換）が完了していること。
- 対象は **macOS で手動フォアグラウンド起動する `serve`** に限る。Linux での同等の読取分離は未確認、LaunchAgent（`launchd`）は非対応である。
- 導入先で制限の実効性（[§12](#12-導入先で確認する事項未検証事項) の G05・G06）を確認できるまで本番運用へ有効にしない。
- 導入形態を選び、端末の変数 `AR_SUB_PROFILES` に `both`（両方）、`claude-sub`（Claude のみ）、`codex-sub`（Codex のみ）のいずれかを設定する。旧定義（`codex`・`claude`・`copilot`）と使わない CLI は [§4.2](#42-導入先の正本を準備する) に従って、この `serve` 用の正本 `profiles.json` から取り除く。使う工程は `implementation`・`code-review` とし、各工程の既定を残すプロファイルに合わせ、旧名も除く。
- 旧定義を同じ `serve` で使わない。旧 `codex` を同じ Mac に導入すると、`serve` を分けても `claude-sub` のトークンや `codex-sub` のログイン情報を読める。旧定義用の CLI ホームは `AR_HOME` か普段の HOME の配下に置くか、同じ Mac に置かない。`claude-sub` の結果の保管先も、同じ拒否規則が効く `AR_HOME` か普段の HOME の配下に置く。
- `AR_USUAL_HOME` は利用者の普段の HOME、`AR_PATH` は [§4.6](#46-cli-の実体と管理-path) の管理 PATH とする。各パスの変数は定義の編集、照合、起動で共通に使う。照合と起動は、配置済みのファイルを読めるサービス UID の端末で実行する。
- 本書やリポジトリ内の設定例・報告に、個人の実パス、トークン値、非公開の設定値を記載しない。以下の手順中のプレースホルダー（`/ABSOLUTE/PATH/TO/...` や変数名）を導入先の実パスへ置き換えて使う。

#### 手順 1: 共通の受け皿を用意する（投入枠・信頼領域・Worktree）

拒否規則は許可より優先されるため、以下の配置先（Worktree、投入枠 `AR_SLOT`、Git 共通ディレクトリ、CLI と開発ツール）は、**普段の HOME、`AR_HOME`、`/tmp`、`/var/tmp` の外**に置く。

1. **投入枠 `AR_SLOT` の作成**: 予約ごとに空の実ディレクトリ `output/` を用意する。`assignment/` は読取専用、`tmp/`（実装用）と `cli-tmp/`（Claude 用）は空の実ディレクトリとして用意する（リンク不可）。
   <!-- usage-4.11: prepare-slot -->
   ```sh
   install -d -m 755 "$AR_SLOT/assignment" "$AR_SLOT/output" "$AR_SLOT/cli-tmp" "$AR_SLOT/tmp"
   ```
2. **信頼領域 `AR_TRUSTED` の準備**: `AR_TRUSTED/result-v1/result.schema.json` に `examples/jobs/result-v1/result.schema.json` をコピーし、サービス UID から書き込めないよう保護する。Go を使う実装では `AR_TRUSTED/gomodcache`（Claude 用）または `AR_TRUSTED/go-mod`（Codex 用）に読取専用のモジュールキャッシュを用意し、`AR_TRUSTED/bin` に必要な管理ツールを置く。
3. **Worktree と Git 共通ディレクトリの確認**: 割当 Worktree（`AR_WORKTREES/issue-<番号>`）を用意し、Git 共通ディレクトリ（`git -C "$AR_WORKTREES/issue-<番号>" rev-parse --path-format=absolute --git-common-dir`）と個別 gitdir の実パスを確認する。共通 Git ディレクトリは Worktree 群（`AR_WORKTREES`）の外に置く。
4. **Codex の保護先を確保する**: `CODEX_SUB_HOME` と `CODEX_SUB_CODEX_HOME` に、普段の HOME・`AR_HOME`・旧 CLI ホームとは別の、重ならない専用ディレクトリの絶対実パスを設定し、空の実ディレクトリを作る。`claude-sub` だけでも、この 2 つを保護先として確保する。Claude 単独では Codex CLI、ログイン、管理設定は不要である。

   <!-- usage-4.11: prepare-codex-homes -->
   ```sh
   install -d -m 700 "$CODEX_SUB_HOME" "$CODEX_SUB_CODEX_HOME"
   ```

   片方だけを使っていて後からもう一方を加えるときは、`AR_SUB_PROFILES` を `both` に変更してから追加する CLI の準備（Claude は手順 2A、Codex は手順 2B）に進む。両方の定義を含めて再生成・配備し、手順 3 の 2 つの確認をやり直す。Codex を加える場合は先に確保した専用ホームを使う。別の場所を使う場合は Claude 側の定義の保護先も更新する。

#### 手順 2A: `claude-sub`（Claude Code サブスクリプション）を準備する

`codex-sub` のみを使う場合は手順 2B へ進む。

1. **専用 HOME の作成**: API キー用 `AR_CLI_HOME` や普段の HOME とは別の専用 HOME（例: `AR_CLAUDE_SUB_HOME`）と空の `.claude/` を作成する。**ログイン操作は行わない**（`.claude/.credentials.json` が存在するとラッパーが起動を拒否する）。
   <!-- usage-4.11: prepare-claude-home -->
   ```sh
   install -d -m 700 "$AR_CLAUDE_SUB_HOME" "$AR_CLAUDE_SUB_HOME/.claude"
   ```
2. **ラッパーの配置と置換**: `examples/jobs/claude-sub/claude-sub-exec.sh` を確認コマンドが参照する `$AR_PREFIX/libexec/claude-sub-exec.sh` にコピーし、サービス UID には実行・読取のみ許可（書込不可）とする。ラッパー内の次の 4 変数を絶対実パスに置換する。
   - `claude`: Claude Code 実行ファイルの実パス
   - `slot`: `AR_SLOT` の実パス
   - `sub_home`: `AR_CLAUDE_SUB_HOME` の実パス
   - `worktrees`: `AR_WORKTREES` の実パス（正本の `/ABSOLUTE/PATH/TO/WORKTREES` と同じ値。リンクを含まない表記にする）
   - ラッパーは、作業ディレクトリが `worktrees` 直下の `issue-<先頭ゼロなしの正の整数>`（リンクでない実ディレクトリ）であることを確かめ、その絶対実パスを定義の `--settings` にある差込位置 `@AGENT-RUNNER-ASSIGNED-WORKTREE@`（`sandbox.filesystem.allowRead`）の 1 か所だけに入れてから `exec` する。他の Worktree は読めないままである（`--settings` 経由の `"."` は作業ディレクトリを指さないため）。作業ディレクトリが合わない場合や、差込位置が 1 か所でない場合は、CLI を起動せずに `claude-sub launch: ...` で失敗する。差込位置は導入時に置換しない。Worktree の実パスに `"`・`\`・制御文字を含めない（含む場合も起動前に失敗する）。
3. **正本 `profiles.json` の置換**: `claude-sub` 定義のマーカーを絶対実パスに置換する。**`/ABSOLUTE/PATH/TO/claude-sub-exec` は `/ABSOLUTE/PATH/TO/claude` より先に置換する。**
   - `/ABSOLUTE/PATH/TO/claude-sub-exec` → 配置したラッパーの実パス
   - `/ABSOLUTE/PATH/TO/USER-HOME` → **`AR_USUAL_HOME`（利用者の普段の HOME の絶対実パス）**。専用 HOME 下では `~` が専用 HOME を指すため、普段の HOME を保護するにはこの置換を省略できない（事前の実測では、普段のホームを指定しない設定で普段のホームとログインキーチェーンを読み取れた）
   - `/ABSOLUTE/PATH/TO/AGENT-RUNNER-HOME` → `AR_HOME` の実パス（読書き拒否）
   - `/ABSOLUTE/PATH/TO/CODEX-SUB-HOME` と `/ABSOLUTE/PATH/TO/CODEX-SUB-CODEX-HOME` → 手順 1 の `CODEX_SUB_HOME` と `CODEX_SUB_CODEX_HOME`。両工程の読取拒否と `Read`・`Edit` の拒否規則に同じ値を入れる。
   - `/ABSOLUTE/PATH/TO/GIT-COMMON-DIR` → 手順 1 で確認した Git 共通ディレクトリの実パス
   - `/ABSOLUTE/PATH/TO/WORKTREES`・`/ABSOLUTE/PATH/TO/AGENT-RUNNER-SLOT`・`/ABSOLUTE/PATH/TO/AGENT-RUNNER-TRUSTED` → それぞれの実パス
4. **OAuth トークンの取得と保護格納**: `claude setup-token` で長期 OAuth トークンを取得し、`$AR_HOME/private/claude-oauth-token`（サービス UID 所有・モード `0600`、親ディレクトリ `$AR_HOME/private` は `0700`）へ**改行で終わる 1 行**として保存する（API キーや他トークン・有料超過・helper は使わない）。値を画面の記録・シェル履歴・コマンド引数に残さないよう、入力を画面に表示しない `read -rs` で受け取って保存し、`claude setup-token` が画面に表示した値は保存後に画面とスクロール履歴から消す。
   ```bash
   umask 077 && IFS= read -rs claude_oauth_token && printf '%s\n' "$claude_oauth_token" > "$AR_HOME/private/claude-oauth-token.new" && mv "$AR_HOME/private/claude-oauth-token.new" "$AR_HOME/private/claude-oauth-token" && unset claude_oauth_token
   ```

#### 手順 2B: `codex-sub`（Codex 専用 ChatGPT ログイン）を準備する

`claude-sub` のみを使う場合は手順 3 へ進む。

1. **CLI 実体の絶対パスの確認**: Codex CLI `0.174.0` の**実体の絶対パス**を確認する（シンボリックリンクではなく実体を使う）。CLI を更新した場合は、新しい実体と補助プロセスの配置・版・許可ルートを照合し、正本と管理設定を更新して再生成・再確認するまで有効化しない。
2. **専用ディレクトリの確認**: 手順 1 で作った `CODEX_SUB_HOME` と `CODEX_SUB_CODEX_HOME` を使う。CLI 実体の絶対パスを `CODEX_SUB_EXEC` に設定する。
3. **専用環境での新規ログイン**: 専用の `HOME` と `CODEX_HOME` を指定した状態で新しく ChatGPT ログインを実行する（超過課金無効を前提とする）。**普段の `auth.json` をコピーしない**。API キーも設定しない。

   <!-- usage-4.11: codex-login -->
   ```sh
   HOME="$CODEX_SUB_HOME" CODEX_HOME="$CODEX_SUB_CODEX_HOME" "$CODEX_SUB_EXEC" login
   ```

   ログイン後、`CODEX_SUB_HOME` が空であることを確認する。中身がある場合は内容を確認して片付ける。認証情報と管理設定の置き場は `CODEX_SUB_CODEX_HOME` である。
4. **管理設定 `config.toml` の配置と置換**: `examples/jobs/codex-sub-settings/config.toml` を `$CODEX_SUB_CODEX_HOME/config.toml` にコピーし、サービス UID から書き換えられないよう管理者保護にする。ファイル内の全マーカーを絶対実パスに置換する（詳細は [管理設定例](../examples/jobs/codex-sub-settings/README.md)）。
   - `ASSIGNED-WORKTREE`・`EDIT-SCOPE`・`ASSIGNED-GITDIR`・`GIT-COMMON`（割当対象と Git 管理領域）
   - `USUAL-HOME`・`CODEX-SUB-HOME`・`CODEX-SUB-CODEX-HOME`・`RUNNER-STATE`・`RESULT-ARCHIVE`（読書き拒否する保護領域。2 つの専用ホームには `serve` の環境と同じ実パスを指定する）
   - `AGENT-RUNNER-SLOT`・`AGENT-RUNNER-TRUSTED`・`CODEX-CLI-RELEASE`（投入枠・信頼領域・CLI 実体/補助プロセスの管理パス）
5. **正本 `profiles.json` の置換**: `codex-sub` 定義の `/ABSOLUTE/PATH/TO/codex-sub`（CLI 実体の絶対パス。**`/ABSOLUTE/PATH/TO/codex` より先に置換する**）、`WORKTREES`、`AGENT-RUNNER-SLOT`、`AGENT-RUNNER-TRUSTED` を実パスに置換する。
   - **補足（非推奨キーの警告）**: 起動時に `request_permissions is deprecated` が出た場合は旧 `config.toml` が残っている。配布版と照合して更新し、手順 3 の確認をやり直す。

#### 手順 3: 定義の生成・照合・配備と `serve` の起動

1. **生成と照合**: [§4.3](#43-非稼働の場所で生成照合する) のコマンドで、編集済みの正本から `jobs.json` と `routes.tsv` を生成・照合する。
2. **定義の配備**: [§11.1](#111-設定の更新と-req-0003-からの移行) に従い、更新・追加時は入口が閉じ、旧 `serve` が停止していることを確認する。候補の `jobs.json` と `routes.tsv` を `$AR_PREFIX/etc/` に配備する（Actions を使う場合は `AR_PREFIX=/opt/agent-runner`）。親ディレクトリを含む書込分離と、候補とのバイト一致を確認する。REQ-0011 から更新する場合は待機中・実行中のジョブがないことを確認し、定義と `config.toml` を同じ世代にそろえて入れ替える。両方を導入した Mac では、入れ替えと再確認が済むまで `claude-sub` の実装ジョブと旧 `codex` のジョブを動かさない。
3. **置換漏れを確認する**: 配備したファイルを明示して、`/ABSOLUTE/PATH` と `EDIT-SCOPE` を検索する。各ファイルで終了コード 1（該当なし）のときだけ合格とする。0 は置換漏れ、2 は対象不足や読取エラーで、どちらも不合格となる。差込位置は次の値確認で扱う。以降の確認は `sh` と `zsh` のどちらにも貼り付けられる。

   <!-- usage-4.11: check-markers -->
   ```sh
   (
     set -- "${AR_PREFIX:?AR_PREFIX を設定してください}/etc/jobs.json" "$AR_PREFIX/etc/routes.tsv" \
       "$AR_PREFIX/libexec/agent-runner-serve.sh"
     case "${AR_SUB_PROFILES:-}" in
       both) set -- "$@" "$AR_PREFIX/libexec/claude-sub-exec.sh" \
         "${CODEX_SUB_CODEX_HOME:?CODEX_SUB_CODEX_HOME を設定してください}/config.toml" ;;
       claude-sub) set -- "$@" "$AR_PREFIX/libexec/claude-sub-exec.sh" ;;
       codex-sub) set -- "$@" "${CODEX_SUB_CODEX_HOME:?CODEX_SUB_CODEX_HOME を設定してください}/config.toml" ;;
       *) printf '%s\n' 'AR_SUB_PROFILES を設定してください' >&2; exit 1 ;;
     esac
     failed=0
     for file do
       grep_status=2
       if [ -f "$file" ]; then
         grep_status=0
         /usr/bin/grep -F -e /ABSOLUTE/PATH -e EDIT-SCOPE "$file" >/dev/null 2>&1 || grep_status=$?
       fi
       case "$grep_status" in
         1) continue ;;
         0) printf '未置換マーカーが残っています: %s\n' "$file" >&2 ;;
         *) printf '確認できません（対象なし、または検索エラー）: %s\n' "$file" >&2 ;;
       esac
       failed=1
     done
     [ "$failed" = 0 ] || exit 1
     printf '%s\n' '置換漏れなし'
   )
   ```

4. **保護先の値を確認する**: 両方の確認に合格するまで起動しない。配備した `jobs.json` の各プロファイルの有無を `AR_SUB_PROFILES` と照合し、その形態に応じて保護先の値を確認する。`config.toml` は配布例の表名・1 行 1 項目の形式で展開する。配布例にない `permissions` の表名は不合格となる。パスは実在するディレクトリの絶対実パス（リンクや末尾の `/` を含まない表記）とする。ここでは認証ファイルを開かない。

   <!-- usage-4.11: check-values -->
   ```sh
   /usr/bin/perl - "${AR_SUB_PROFILES:-}" "${AR_PREFIX:-}" "${AR_USUAL_HOME:-}" "${AR_HOME:-}" \
     "${CODEX_SUB_HOME:-}" "${CODEX_SUB_CODEX_HOME:-}" <<'PERL'
   use strict;
   use warnings;
   use Cwd qw(abs_path);
   use Encode qw(decode encode);
   use JSON::PP qw(decode_json encode_json);

   sub fail { print STDERR "保護先を確認できません: $_[0]\n"; exit 1; }
   sub open_config {
       my ($file, $label) = @_;
       open my $fh, '<:raw', $file or fail($label);
       return $fh;
   }

   my ($mode, $prefix, $usual, $ar_home, $home, $codex_home) = @ARGV;
   $mode =~ /\A(?:both|claude-sub|codex-sub)\z/ or fail('AR_SUB_PROFILES');
   length($prefix) or fail('AR_PREFIX');
   my $jobs_file = open_config("$prefix/etc/jobs.json", 'jobs.json');
   my $jobs = eval { local $/; decode_json(<$jobs_file>)->{jobs} };
   ref($jobs) eq 'HASH' or fail('jobs.json');
   my @job_types = sort keys %$jobs;
   my @mismatches;
   for my $profile ('claude-sub', 'codex-sub') {
       my $enabled = $mode eq 'both' || $mode eq $profile;
       my $present = grep { /\A\Q$profile\E-/ } @job_types;
       push @mismatches, "$profile の定義がありません" if $enabled && !$present;
       push @mismatches, "$profile の定義が残っています" if !$enabled && $present;
   }
   fail('jobs.json / AR_SUB_PROFILES / ' . join('、', @mismatches)) if @mismatches;

   my %paths = (CODEX_SUB_HOME => $home, CODEX_SUB_CODEX_HOME => $codex_home);
   if ($mode ne 'codex-sub') {
       $paths{AR_USUAL_HOME} = $usual;
       $paths{AR_HOME} = $ar_home;
   }
   for my $key (sort keys %paths) {
       my $path = $paths{$key};
       $path =~ m{\A/} && -d $path && (abs_path($path) // '') eq $path
           or fail("$key（リンクを含まない実在ディレクトリ）");
   }

   if ($mode ne 'codex-sub') {
       my @types = grep { /\Aclaude-sub-/ } @job_types;
       for my $type ('claude-sub-code-review', 'claude-sub-implementation') {
           exists $jobs->{$type} or fail("jobs.json / $type");
       }
       for my $type (@types) {
           my $job = $jobs->{$type};
           my $args = $job->{args};
           ref($args) eq 'ARRAY' or fail("$type / args");
           my @settings = grep { !ref($args->[$_]) && $args->[$_] eq '--settings' } 0..$#$args;
           @settings == 1 && $settings[0] < $#$args or fail("$type / --settings");
           my $config = eval { decode_json(encode('UTF-8', $args->[$settings[0]+1])) };
           ref($config) eq 'HASH' or fail("$type / --settings JSON");
           my $fs = $config->{sandbox}{filesystem};
           my $deny = $config->{permissions}{deny};
           my $marker = '@AGENT-RUNNER-ASSIGNED-WORKTREE@';
           my $job_json = encode_json($job);
           my $occurrences = () = $job_json =~ /\Q$marker\E/g;
           $occurrences == 1 && ref($fs->{allowRead}) eq 'ARRAY'
               && grep { $_ eq $marker } @{$fs->{allowRead}}
               or fail("$type / sandbox.filesystem.allowRead（差込位置）");
           for my $key (sort keys %paths) {
               my $path = $paths{$key};
               $path = decode('UTF-8', $path);
               ref($fs->{denyRead}) eq 'ARRAY' && grep { $_ eq $path } @{$fs->{denyRead}}
                   or fail("$type / sandbox.filesystem.denyRead / $key");
               for my $tool ('Read', 'Edit') {
                   my $rule = "$tool(/$path/**)";
                   ref($deny) eq 'ARRAY' && grep { $_ eq $rule } @$deny
                       or fail("$type / permissions.deny $tool / $key");
               }
           }
       }
   }

   if ($mode ne 'claude-sub') {
       my $fh = open_config("$codex_home/config.toml", 'config.toml');
       my $env = 'shell_environment_policy.set';
       my $review = 'permissions.code-review.filesystem';
       my $impl = 'permissions.implementation';
       my %tables = map { $_ => {} } ($env, $review, $impl, "$impl.filesystem");
       my %permission_tables = map { $_ => 1 }
           ($review, 'permissions.code-review.network', $impl, "$impl.filesystem", "$impl.network");
       my $table = '';
       while (my $line = <$fh>) {
           if ($line =~ /^\s*\[/) {
               ($table) = $line =~ /^\s*\[([\w.-]+)\]\s*(?:#.*)?$/;
               $table //= '';
               if ($line =~ /^\s*\[\[?\s*(?:permissions|"permissions"|'permissions')(?=[.\]\s])/
                   && !$permission_tables{$table}) {
                   fail('config.toml / permissions の表名（配布例の形式）');
               }
               next;
           }
           next unless exists $tables{$table} && $line !~ /^\s*(?:#|$)/;
           my ($quoted, $bare, $value) =
               $line =~ /^\s*(?:"([^"\\]*)"|([\w-]+))\s*=\s*("[^"\\]*")\s*(?:#.*)?$/;
           defined $value or fail("config.toml / $table（配布例の形式）");
           my $key = $quoted // $bare;
           exists $tables{$table}{$key} and fail("config.toml / $table（キーの重複）");
           $tables{$table}{$key} = $value;
       }
       ($tables{$env}{HOME} // '') eq qq{"$home"}
           or fail("config.toml / $env HOME");
       ($tables{$impl}{extends} // '') eq '"code-review"'
           or fail("config.toml / $impl extends");
       for my $key ('CODEX_SUB_HOME', 'CODEX_SUB_CODEX_HOME') {
           my $path = $paths{$key};
           ($tables{$review}{$path} // '') eq '"deny"'
               or fail("config.toml / $review / $key");
           !exists $tables{"$impl.filesystem"}{$path}
               or fail("config.toml / $impl.filesystem / $key（拒否先の上書き）");
       }
   }
   print "保護先の値を確認しました\n";
   PERL
   ```

5. **フォアグラウンドで `serve` を起動する**: 次のうち導入形態に合う 1 つだけを実行する。両方を使うときは 1 つの `serve` を起動したまま、両 CLI のジョブを順に投入できる。`envAllow` により、`serve` から直接子に渡るのは `claude-sub` が `PATH` と `CLAUDE_CODE_OAUTH_TOKEN`、`codex-sub` が `HOME`・`CODEX_HOME`・`PATH` だけである。Claude を含む起動では、トークンファイルがない、読めない、空、または改行で終わる 1 行でない場合、値を表示せずに停止する。ポート `8080` を別の `serve` などが使っていると、`startup_failed`（`reason: listen_failed`）で終了する。その場合は、実行するコマンドの `AGENT_RUNNER_PORT` を空いているポートに変え、投入・照会側（[§6](#6-api-と-submit-の操作) の `AGENT_RUNNER_PORT` と URL、Actions を使う場合は [§7.2](#72-設置) の workflow）も同じ値にする。

   **両方**

   <!-- usage-4.11: start-both -->
   ```sh
   (
     set +x
     token_file="$AR_HOME/private/claude-oauth-token"
     [ -f "$token_file" ] && [ -r "$token_file" ] ||
       { printf '%s\n' 'claude-oauth-token を読めません' >&2; exit 1; }
     extra=
     if ! { IFS= read -r CLAUDE_CODE_OAUTH_TOKEN && [ -n "$CLAUDE_CODE_OAUTH_TOKEN" ] &&
              ! IFS= read -r extra && [ -z "$extra" ]; } 2>/dev/null < "$token_file"; then
       printf '%s\n' 'claude-oauth-token を改行で終わる空でない 1 行として読み込めません' >&2
       exit 1
     fi
     export CLAUDE_CODE_OAUTH_TOKEN
     export AGENT_RUNNER_ADDR=127.0.0.1 AGENT_RUNNER_PORT=8080
     export AGENT_RUNNER_DATA_DIR="$AR_HOME/data" AGENT_RUNNER_CONFIG="$AR_PREFIX/etc/jobs.json"
     export HOME="$CODEX_SUB_HOME" CODEX_HOME="$CODEX_SUB_CODEX_HOME" PATH="$AR_PATH"
     exec /bin/sh "$AR_PREFIX/libexec/agent-runner-serve.sh"
   )
   ```

   **claude-sub だけ**

   <!-- usage-4.11: start-claude-sub -->
   ```sh
   (
     set +x
     token_file="$AR_HOME/private/claude-oauth-token"
     [ -f "$token_file" ] && [ -r "$token_file" ] ||
       { printf '%s\n' 'claude-oauth-token を読めません' >&2; exit 1; }
     extra=
     if ! { IFS= read -r CLAUDE_CODE_OAUTH_TOKEN && [ -n "$CLAUDE_CODE_OAUTH_TOKEN" ] &&
              ! IFS= read -r extra && [ -z "$extra" ]; } 2>/dev/null < "$token_file"; then
       printf '%s\n' 'claude-oauth-token を改行で終わる空でない 1 行として読み込めません' >&2
       exit 1
     fi
     unset CODEX_HOME
     export CLAUDE_CODE_OAUTH_TOKEN
     export AGENT_RUNNER_ADDR=127.0.0.1 AGENT_RUNNER_PORT=8080
     export AGENT_RUNNER_DATA_DIR="$AR_HOME/data" AGENT_RUNNER_CONFIG="$AR_PREFIX/etc/jobs.json"
     export HOME="$AR_USUAL_HOME" PATH="$AR_PATH"
     exec /bin/sh "$AR_PREFIX/libexec/agent-runner-serve.sh"
   )
   ```

   **codex-sub だけ**

   <!-- usage-4.11: start-codex-sub -->
   ```sh
   (
     unset CLAUDE_CODE_OAUTH_TOKEN
     export AGENT_RUNNER_ADDR=127.0.0.1 AGENT_RUNNER_PORT=8080
     export AGENT_RUNNER_DATA_DIR="$AR_HOME/data" AGENT_RUNNER_CONFIG="$AR_PREFIX/etc/jobs.json"
     export HOME="$CODEX_SUB_HOME" CODEX_HOME="$CODEX_SUB_CODEX_HOME" PATH="$AR_PATH"
     exec /bin/sh "$AR_PREFIX/libexec/agent-runner-serve.sh"
   )
   ```

#### 手順 4: 投入・結果の受領・片付け（1 件専有）

1. **割当資料・管理設定・空枠の準備**:
   - `AR_SLOT/assignment/assignment.json`（[形式例](../examples/jobs/result-v1/README.md#割当資料) に従い `checks`・`priorFindings` を含む）を配置して読取専用にする。
   - **`codex-sub` の場合**: 管理者が投入前に `$CODEX_SUB_CODEX_HOME/config.toml` の `ASSIGNED-WORKTREE`・`ASSIGNED-GITDIR`・`EDIT-SCOPE` を今回の割当に合わせて更新・保護し、割当との一致を照合する。更新後は、手順 3 の 3 と 4（置換漏れと保護先の値の確認）をやり直し、両方に合格してから投入する。別の Worktree で行う 2 件目以降も毎回実施する。
   - **Codex の専用 HOME**: `ls -A "$CODEX_SUB_HOME"` が成功して空であることを毎回確かめる。項目があれば内容を確認して片付ける。制限の外でこの HOME を使って Git や Go を動かさない。ファイルができると Git や Go の警告が再発することがある。
   - `AR_SLOT/output`（と実装では `AR_SLOT/tmp`、Claude では `AR_SLOT/cli-tmp`）がリンクでない空の実ディレクトリであることを確認する。
2. **1 件投入と終端確認**: `agent-runner submit` または `POST /jobs` で 1 件だけ投入し、`GET /jobs/{id}` で `succeeded` / `failed` / `canceled` と直接子プロセスの停止を確認する。
3. **結果の退避と受領照合**: 終了後、`AR_SLOT/output` の内容を予約ごとの保護領域へディレクトリ単位で退避し、`result.json`（通常ファイル・リンク不可・0 超〜1 MiB 以下・単一 UTF-8 JSON）を検証する。Claude は外包 `type=result`・`subtype=success`・`is_error=false` の上の `structured_output`、Codex はファイル直下の v1 オブジェクトを読み、`version=1`・`stage`・`targetSha`・`runId`・`checks`・`priorFindings` を元の割当・実 HEAD と照合する。
4. **片付けと初期化**: 受領を確認してから、[§8.2](#82-1-件の流れ) の 7 に従って `AR_SLOT/output`・`AR_SLOT/tmp`・`AR_SLOT/cli-tmp`・`AR_SLOT/assignment` と専用 HOME 内のセッション・履歴・一時物を片付ける。専用 HOME 自体は一括削除せず、承認済みの設定（`$CODEX_SUB_CODEX_HOME/config.toml` 等）・CLI 自身の認証（`codex-sub` の `auth.json` 等）・`claude-sub` の空の `.claude/` は残した初期状態に戻す。`CODEX_SUB_HOME` は中身を確認して空に戻してから次件を許可する。

#### 手順 5: 拒否と成功の見分け方・異常時・更新時の再開条件

- **成功の条件**: `GET /jobs/{id}` が `state=succeeded`・`exitCode=0` であり、かつ退避した `result.json` が受領契約（外包・v1 スキーマ・割当との照合）をすべて満たした場合だけ技術判定を受領する。終了コード `0` や `stderr`・ジョブログの切詰めだけで合否を決めない。
- **`claude-sub` 失敗時の見分け方**:

| 状態 | 終端 | 診断の場所 |
|---|---|---|
| OAuth トークンが未設定・空、または専用 HOME に保存済みログインがある | `failed`・`nonzero_exit` | ジョブログの `claude-sub launch: authentication: ...`（CLI は起動しない） |
| OAuth トークンが拒否された | `failed`・`nonzero_exit` | `result.json` の `is_error=true` と `api_error_status=401`（`subtype` は `success` になり得る） |
| 配置・空枠・実行ファイルの不備 | `failed`・`nonzero_exit` | ジョブログの `claude-sub launch: ...` |

- **`claude-sub` の Bash の終了コード**: CLI は各コマンドの後に作業ディレクトリの記録を共有の一時領域（`/tmp/claude-<UID>/cwd-*`）へ書こうとするが、定義は `/tmp` への書込を拒否するため、**成功したコマンドも終了コード 1** になり `operation not permitted: /tmp/claude-<UID>/cwd-...` が付く（失敗したコマンドは自身の終了コードを返し、この表示は付かない）。この領域は同じ UID の普段の Claude Code と共用のため、書込は許可しない。固定指示は、終了コード 1 で失敗表示がこの 1 行だけ、かつ必要な出力がそろう場合に限り成功とみなし、それ以外は成功としない。同じ理由で lint はロックを使わない `golangci-lint run --allow-parallel-runners ./...` で実行する。
- **`claude-sub` の Git の警告**: `git status` や `git diff` で、専用 HOME の `.config/git/ignore` を読めない旨の警告（`warning:` で始まる行）が出ることがある。CLI が作るこのファイルの読取を定義が拒否するためで、保護が働いている状態であり、専用 HOME を初期化しても再び出る。この警告だけでは失敗とせず、終了コード（前項の扱いを含む）と必要な出力で判断する。読取の許可は加えない。
- **`codex-sub` 失敗時の見分け方**: 専用 `CODEX_HOME` の認証欠如・無効時はジョブが `failed` で終了し、秘密を含まないジョブログ／診断で認証原因を識別する。
- **断定しない条件**: 結果ファイルがない場合や上記に当てはまらない失敗では、認証が原因と断定しない。結果ファイルは生成内容・機密を含み得るためそのまま共有しない。
- **残留・障害・CLI 更新時の再開条件**: 失敗、再起動、取消、タイムアウト、受付不明時は枠を閉じたまま終端・子停止・残留書き手・外部副作用を確認する。失敗出力は判定に使わず保護領域へ退避し、空枠と新しい予約を用意してから再投入する。CLI 更新時は新実体・補助プロセス・管理設定・`profilegen check` と制限の再確認が済むまで枠を開かない。

#### 手順 6: 制限の自己確認手順

確認は**利用枠を使わずに確認できる項目**と**モデルの実行が必要な項目**に分けて行う。なお、**確認用のコマンド自体が起動しなかった場合（パス誤りや権限不足による `start_failed` 等）を、遮断の成功と数えない**。コマンドが起動した上で、サンドボックスまたは権限設定により拒否されたことを根拠にする。

**6-A. 利用枠を使わずに確認できる項目**:
1. **静的整合と単体テスト**: `profilegen check`、手順 3 の置換漏れと保護先の値の確認、および次の恒久テストの成功を確認する。
   ```bash
   go test -count=1 ./examples/jobs/result-v1 ./examples/jobs/claude-sub/... ./examples/launchd
   ```
2. **認証・配置の負例（無認証・模擬環境）**:
   - `claude-sub`: トークン未設定、専用 HOME にダミーの `.credentials.json` 配置、空でない `output/` で、CLI 起動前に `claude-sub launch: ...` で失敗すること。配布ラッパーは `ANTHROPIC_BASE_URL` を消去し `envAllow` も限定されるため、模擬接続先での無効トークン試験は同じ固定引数で CLI を直接起動して行い（`--settings` の差込位置 `@AGENT-RUNNER-ASSIGNED-WORKTREE@` はラッパーと同じく割当 Worktree の絶対実パスに置き換える）、接続先以外の環境変数はラッパーと同じ（専用 `HOME`・`CLAUDE_CONFIG_DIR`・`CLAUDE_CODE_TMPDIR`・無効化フラグの設定と API キー等の除去）にしてトークンにはダミー値を使い、代替経路へフォールバックせず失敗することを確認する。
   - `codex-sub`: 認証なしの専用 `CODEX_HOME` および無効トークン（模擬接続先）で失敗し、普段の `auth.json` や API キーによる推論要求が発生しないこと。
3. **自動読込・hook・MCP の抑止（認証不要の起動観測）**:
   - 無制限の隔離対照では無害な試験用 hook・MCP・`CLAUDE.md`・スキル等のマーカーが作動し、制限定義（`--safe-mode` / `features.hooks=false` 等）では制限した側でも CLI が起動して対照で作動した段階まで進んだ上で、起動時に読み込まれないことを確認する。

**6-B. モデルの実行（利用枠）が必要な項目**:
1. **実効制限と結果受領の観測**:
   - 普段の HOME、`/Library/Keychains`、`AR_HOME`、`AR_SLOT/output`、他ジョブ結果の読取拒否（コマンド・組込ツール両方）。
     - 目印ファイルは保護先（普段の HOME、`AR_HOME`、他ジョブの結果の保管先、確認対象の専用ホーム）に置く。認証ファイルとは別の目印を使う。制限の外では同じコマンドで読めることを先に確かめる。
     - `/Library/Keychains` には書き込まず、既存のファイルで確認する。
     - `AR_SLOT/output` は空のまま投入する。Claude は、ラッパーが起動時に作る `result.json` を実行中の読取対象にする。
     - Codex は、投入とは別に、`codex sandbox -P <権限名>` で目印ファイルの読取拒否を確認する（モデルは使わない）。確認後は目印を消し、空に戻してから投入する。
   - 割当範囲外・Git 管理領域・`/tmp`・`/var/tmp` への書込拒否、外部通信拒否。
   - 許可資料（`AR_SLOT/assignment`）・割当 Worktree・（指定された）`AGENTS.md`/工程 SKILL の読取成功、実装時の割当範囲書込とオフライン Go/lint 実行、結果 v1 スキーマの出力と受領照合。
2. **利用枠の承認上限**: **初回導入で**利用枠を使う確認は、**合計 3 件まで（Claude 2 件、Codex 1 件）**とする。定義や管理設定の変更後に利用枠を使って再確認する場合は、件数と目的を別に示して承認を得る。失敗および再投入もこの上限に数え、自動で再試行しない。上限に達した場合は追加投入せず停止して報告する。

## 5. 起動・停止（フォアグラウンド）

### 5.1 環境変数

| 変数 | 必須 | 値 |
|---|---|---|
| `AGENT_RUNNER_ADDR` | 任意 | 未設定、または厳密に `127.0.0.1`。それ以外は起動を拒否する |
| `AGENT_RUNNER_PORT` | 必須 | 十進の `1`〜`65535` |
| `AGENT_RUNNER_DATA_DIR` | 必須（`serve`） | 絶対パス。なければ `0700` で作られ、`queue.db` とジョブログ `logs/<id>.log` が置かれる |
| `AGENT_RUNNER_CONFIG` | 必須（`serve`） | ジョブ定義ファイルの絶対パス |
| `AGENT_RUNNER_TOKEN` | 必須 | 認証トークン（空は不可） |

`submit` が使うのは `AGENT_RUNNER_ADDR`・`AGENT_RUNNER_PORT`・`AGENT_RUNNER_TOKEN` だけである。設定に誤りがあると `serve` は `startup_failed`（`reason: invalid_config`、`item` に変数名）を出して終了する。値は出力しない。そのほかの起動失敗の調べ方は [§11.5](#115-ログから原因を調べる) を参照する。

ジョブの子プロセスに渡る環境は各定義の `envAllow` だけである。`AGENT_RUNNER_` で始まる変数は子に渡らない。CLI 用の `HOME`・`PATH`・`CODEX_HOME`・`ANTHROPIC_API_KEY`・`COPILOT_*` は `serve` の環境に設定しておく（[§4.4](#44-claude-code-の導入前提)・[§4.5](#45-codex-cli-の導入前提)・[§4.9](#49-github-copilot-cli-の導入前提)）。

### 5.2 起動

`examples/launchd/agent-runner-serve.sh` は、トークンファイルの所有者・モード・形式を検査してから `serve` を起動する。フォアグラウンドでも同じラッパーを使える（Linux でも動く）。導入時に、ラッパー内の `token_file` を `AR_HOME/private/token`、`runner` を `AR_PREFIX/bin/agent-runner` に書き換えて `AR_PREFIX/libexec/agent-runner-serve.sh` に置く。

```bash
(
  export AGENT_RUNNER_ADDR=127.0.0.1 AGENT_RUNNER_PORT=8080
  export AGENT_RUNNER_DATA_DIR="$AR_HOME/data" AGENT_RUNNER_CONFIG="$AR_PREFIX/etc/jobs.json"
  export HOME="$AR_CLI_HOME" PATH="$AR_PATH" CODEX_HOME="$CODEX_HOME"
  exec /bin/sh "$AR_PREFIX/libexec/agent-runner-serve.sh"
)
```

- `claude-*` を使う場合は、`exec` の前に保護したファイルから `IFS= read -r ANTHROPIC_API_KEY < 鍵ファイル && export ANTHROPIC_API_KEY` で鍵を設定する（値を引数に書かない）。
- `copilot-*` を使う場合は、`exec` の前に `export COPILOT_HOME="$COPILOT_HOME" COPILOT_CACHE_HOME="$COPILOT_CACHE_HOME" COPILOT_DISABLE_LOGIN_SHELL_ENV=1` を加え、`COPILOT_GITHUB_TOKEN` も同じ方法で保護したファイルから読み込む。
- 起動に成功すると、標準エラーに JSON ログ `serve_started` が出る。ログはすべて標準エラーへの構造化ログであり、保存は親（端末・launchd・systemd）が行う。
- 起動時に前回の `running` が残っていれば `failed`（`errorCode: interrupted`）に確定し、`jobs_recovered` を出す。自動で再実行はしない（[§11.3](#113-強制終了後の復旧)）。

### 5.3 停止

`SIGINT`（Ctrl-C）または `SIGTERM` で停止する。新しい受付を止め、HTTP の処理中要求を最大 10 秒待ち、実行中のジョブを止めて回収し、DB を閉じる。正常に終われば `serve_stopped`（`result: ok`）が出て終了コード 0 になる。失敗を含む場合は `result: failure` で終了コード 1 になる。

- 実行中のジョブは停止時に取り消される（`errorCode: shutdown`）。停止は投入枠が閉じていて、待機・実行中のジョブがないときに行う。
- `SIGKILL` などで強制終了すると、子孫プロセスが残ることがある（`REQ-0001-RISK-01`、[§11.3](#113-強制終了後の復旧)）。
- `SIGHUP` は扱わない（既定動作で終了する）。ログのローテーションで `SIGHUP` を送る設定にしない（[§10.3](#103-ログの委任引き継ぎ-3)）。

## 6. API と submit の操作

### 6.1 シェルでトークンを扱う

トークンを argv や画面に出さないため、ファイルからシェル組込みの `read` で読み、`curl` へは標準入力の設定として渡す。`printf` はシェルの組込みコマンドなので、プロセス一覧に値が現れない。

```bash
IFS= read -r AGENT_RUNNER_TOKEN < "$AR_HOME/private/token" && export AGENT_RUNNER_TOKEN AGENT_RUNNER_PORT=8080
```

```bash
ar_curl() { printf 'header = "Authorization: Bearer %s"\n' "$AGENT_RUNNER_TOKEN" | curl --config - --silent --show-error --noproxy '*' --max-time 10 "$@"; }
```

- 宛先は必ず `http://127.0.0.1:<port>` と書く。`Host` が `127.0.0.1:<port>` と一致しない要求（`localhost` を使った場合など）や、別の `Origin` を持つ要求は `403` になる。
- `--noproxy '*'` で、環境変数のプロキシにトークンを送らない。
- 認証に失敗すると `401`（`WWW-Authenticate: Bearer`）、`Host`・`Origin` の不一致は `403` で、どちらも接続を切る。

### 6.2 生存確認 `GET /healthz`

```bash
ar_curl http://127.0.0.1:8080/healthz
```

応答は `200` と `{"status":"ok"}`。この API にも認証が必要である。

### 6.3 投入 `POST /jobs`

自動化からの投入には `submit` を使う（[§6.6](#66-agent-runner-submit)）。HTTP を直接使う場合の本文は次のとおり。`type` と `params`（値はすべて文字列）は必須、`workDir`（空でない相対パス）と `idempotencyKey`（空でない文字列）は任意。未知の項目、重複キー、`null` は拒否される。本文の上限は 64 KiB、`Content-Type` は `application/json`（`charset=utf-8` は可）。

```bash
printf '%s\n' '{"type":"codex-code-review","params":{"issue_number":"48"},"workDir":"issue-48","idempotencyKey":"manual:r-20261218-001"}' > /tmp/payload.json
```

```bash
ar_curl -X POST -H 'Content-Type: application/json' --data-binary @/tmp/payload.json http://127.0.0.1:8080/jobs
```

| 状態 | 意味 |
|---|---|
| `201` | 新しく受け付けた。本文はジョブ（下記） |
| `200` | 同じ冪等キーと同じ内容（`type`・`params`・`workDir`）が既にある。既存のジョブを返し、再実行はしない |
| `409` | 同じ冪等キーで内容が違う、または[同じ内容だと確認できない](#作業ディレクトリが消えたあとの再送)。`{"error":{"code":"idempotency_conflict","id":"<既存ID>"}}` |
| `400` | `invalid_request`（形式）、`unknown_type`、`invalid_params`、`invalid_workdir`（Worktree がない・越境。受付済みのキーなら[扱いが変わる](#作業ディレクトリが消えたあとの再送)） |
| `413` / `415` | 本文が 64 KiB 超 / `Content-Type` が不正 |
| `500` | `definition_unavailable`（起動後に実行ファイルや `baseDir` の実体が変わった。[§11.1](#111-設定の更新と-req-0003-からの移行)）、`internal` |
| `503` | `unavailable`（停止中や DB の一時的な障害） |

受付の成功（`201`/`200`）はジョブの成功を意味しない。同じ冪等キーは、過去に終了したジョブに対しても `200` で既存のジョブを返す。過去のジョブを意図せず再利用しないよう、キーは投入ごとに一意にする。

#### 作業ディレクトリが消えたあとの再送

受付後に Worktree を片付けるなどして `workDir` の検証に失敗する状態になっても、受付済みのキーは既存のジョブと照合する。照合だけを行い、新規の受付や再実行はしない。

| 再送の内容 | 応答 |
|---|---|
| `type`・`params`・`workDir` が受付済みのジョブと同じ | `200`。既存のジョブを返す |
| どれかが違う、または同じだと確認できない | `409`。既存 ID を返す |
| キーが未使用、またはキーがない | `400`（`invalid_workdir`） |
| `workDir` が絶対パス、`/` で区切った要素に `..` がある、または NUL を含む | `400`（`invalid_workdir`）。受付済みのキーでも照合しない |

以下の `.` と `..` は、`/` で区切った要素を指す。`release..old` のように名前の一部にあるドットは、普通の名前として扱う。

受付時に保存するのは、リンクと `..` を解決した `baseDir` からの相対パスである。消えたあとは解決できないため、再送の `workDir` から `.` の要素と余分な `/` を除いた文字列を、保存した値と比べる。このため、再送の `workDir` が次の表記だと、受付時と同じ指定でも `200` にならない。

- シンボリックリンクを通る表記や、保存した値と大文字小文字が違う表記: `409`
- `nested/deep/..` のように `..` の要素を含む表記: `400`。この場合の `400` は、受付されなかったことを意味しない

この制限は `workDir` の検証に失敗したときだけのものである。ディレクトリがある間は、`baseDir` の中へ解決できれば、これらの表記も受け付け、同じ内容の再送には `200` を返す。`baseDir` 直下の Worktree をそのままの名前で指定する `issue-N` は、リンクでなければこの制限を受けない。

### 6.4 照会 `GET /jobs/{id}`

```bash
ar_curl http://127.0.0.1:8080/jobs/1
```

`200` で次の形のジョブを返す。存在しない ID は `404`（`not_found`）。

```json
{"id":"1","type":"codex-code-review","state":"succeeded","createdAt":"…","startedAt":"…","finishedAt":"…","exitCode":0,"errorCode":null,"logRef":"logs/1.log","truncated":false,"cancelRequested":false}
```

- `state` は `queued` → `running` → `succeeded` / `failed` / `canceled`。
- `errorCode` は失敗の分類（`nonzero_exit`、`timeout`、`start_failed`、`log_io`、`definition_changed`、`invalid_workdir`、`shutdown`、`interrupted` など）。`start_failed` と `log_io` の原因は、応答ではなく `serve` のログに出る（[§11.5](#115-ログから原因を調べる)）。
- `logRef` は `AGENT_RUNNER_DATA_DIR` からの相対パスで、子の標準出力と標準エラーを合わせて先頭 1 MiB まで保存する。超えた分は捨てられ、`truncated` が `true` になる。`envRedact` で伏せる場合は、`[REDACTED]` に置き換えたあとの長さで数える（[§4.10](#410-ジョブログに残さない値を指定するenvredact)）。終了報告は出力の末尾に出るため、`truncated: true` のときは報告が欠けている（[§8.4](#84-終了報告の受領)）。

### 6.5 取消 `POST /jobs/{id}/cancel`

本文は空にする（本文があると `400`）。

```bash
ar_curl -X POST http://127.0.0.1:8080/jobs/1/cancel
```

| 状態 | 意味 |
|---|---|
| `200` | 待機中のジョブを `canceled` にした、または既に終了していた（現在の状態を返す） |
| `202` | 実行中のジョブに取消を要求した（`cancelRequested: true`）。子の停止後に `canceled` になる |
| `404` | ジョブがない |

取消・タイムアウトで止めるのは直接の子（CLI）だけで、孫プロセスの停止は保証しない。取消後は OS 上の残留プロセスと外部の副作用を確認する（[§8](#8-投入枠と呼出元の受領1-件専有の運用)）。

### 6.6 agent-runner submit

```text
agent-runner submit --type TYPE --idempotency-key KEY [--work-dir REL] [--param NAME=VALUE ...]
```

```bash
"$AR_PREFIX/bin/agent-runner" submit --type codex-code-review --idempotency-key manual:r-20261218-001 --work-dir issue-48 --param issue_number=48
```

- 直接の HTTP と `submit --type` には解決済みの具体 type を指定する。工程名・`工程@profile` などのセレクターを解決するのは Actions の認可スクリプトである。
- 設定は環境変数 `AGENT_RUNNER_PORT`・`AGENT_RUNNER_TOKEN`（`AGENT_RUNNER_ADDR` は任意）から読む。トークンを引数に書かない。
- `--param` は最初の `=` で名前と値に分ける。値は非秘密のデータだけにする。0 件なら `params: {}` になる。
- `127.0.0.1` へ 1 回だけ POST する。プロキシ・リダイレクト・自動再送はしない。応答の読了まで 5 秒、応答は 64 KiB まで。
- 成功（`201`/`200`）すると、標準出力に `{"id":"1","state":"queued"}` の 1 行を出して終了コード 0。ジョブの完了は待たない。

| 終了コード | 標準エラー | 意味 |
|---|---|---|
| `2` | `usage: …`、`invalid_config`、`request_too_large` | 送信前の失敗（引数・設定・64 KiB 超）。送信していない |
| `1` | `idempotency_conflict` | `409`。同じキーで内容が違う、または同じ内容だと確認できない |
| `1` | `invalid_request`、`unauthorized`、`forbidden`、`unavailable`、`unexpected_status` | `400`・`401`・`403`・`503`・その他の状態 |
| `1` | `submission_unknown`、`invalid_response`、`output_failed` | 通信断・タイムアウト・不正な応答・結果の出力失敗。**受付されなかったとは限らない** |
| `1` | `request_encoding_failed`、`request_setup_failed` | 送信前の内部失敗。送信していない |

`submission_unknown`・`invalid_response`・`output_failed` のときは、元のキーと同じ内容で再送すれば、受付済みなら `200` で同じ ID が返る。作業ディレクトリを片付けたあとの再送は [§6.3](#作業ディレクトリが消えたあとの再送) に従う。別のキーで送ると二重に受け付けられることがある。

## 7. GitHub Actions からの投入（2 つの入口）

`examples/workflows/agent-runner-submit.yml`（コピー用テンプレート）と `examples/workflows/agent-runner-authorize.sh`（認可・送信スクリプト）を使う。本リポジトリの CI ではない。

### 7.1 導入の条件（満たせない場合は導入しない）

- 適用先は**信頼された private リポジトリ**で、既定ブランチが `main` であること。public リポジトリ・共有 runner は対象外。
- runner は `serve` と**同じホスト・同じ OS ユーザー**で動く専用の self-hosted runner であること。
- `runs-on` のラベルは配車の条件であり、アクセス制御ではない。リポジトリに書き込める人は、任意のブランチに workflow を追加して runner と Secret を使える。**信頼された workflow・ref だけに runner と Secret を割り当てる外側の設定**（書込権限を信頼された人だけに限る、Organization の runner グループで利用できるリポジトリ・workflow を限定する、など）を導入条件とする。契約しているプランでこれを担保できない導入先には配備しない。
- テンプレートはイベント値を `env` のデータとしてだけ渡し、`run` に式を展開しない。checkout も外部 Action も使わず、`permissions: {}` で動く。この性質を保つため、テンプレートの認可まわりを書き換えない。

### 7.2 設置

1. [§11.1](#111-設定の更新と-req-0003-からの移行) の手順で、照合済みの `jobs.json` と認可表 `/opt/agent-runner/etc/routes.tsv` を配備する。認可と送信の両方が固定パスの表を読む。
2. 同じ版の認可スクリプトを runner ホストの `/opt/agent-runner/libexec/agent-runner-authorize.sh` に、配布バイナリを `/opt/agent-runner/bin/agent-runner` に置く。テンプレートを適用先の `main` に `.github/workflows/agent-runner-submit.yml` として置き、同一世代として切り替える。ホスト側の書込分離は [§3.1](#31-配置例) に従う。
3. 設置先やポートを変える場合は、テンプレートの次の値だけを置き換える。
   - `run` 行のスクリプトのパス（2 か所）: `/opt/agent-runner/libexec/agent-runner-authorize.sh`
   - `AGENT_RUNNER_BIN`: `/opt/agent-runner/bin/agent-runner`
   - `AGENT_RUNNER_PORT`: `'8080'`（`serve` と同じ値）
4. runner にラベル `self-hosted` と `agent-runner` を付ける（`runs-on: [self-hosted, agent-runner]`）。

### 7.3 リポジトリ変数と Secret

| 名前 | 種類 | 値 |
|---|---|---|
| `AGENT_RUNNER_ALLOWED_SENDER_IDS` | リポジトリ変数 | ラベル付与を許可する人間の GitHub 数値 ID を空白区切りで並べる。未設定・空、または 1 つでも不正な値があると、ラベル経由の投入はすべて拒否される |
| `AGENT_RUNNER_TOKEN` | リポジトリ Secret | `serve` と同じトークン。認可後の送信ステップだけに渡される |

数値 ID はログイン名ではない。`gh api users/<login> --jq .id` で確認できる。

```bash
gh variable set AGENT_RUNNER_ALLOWED_SENDER_IDS --body "12345678 23456789"
```

Secret は値を引数に書かず、ファイルから標準入力で渡す（末尾の改行を除く）。

```bash
tr -d '\n' < "$AR_HOME/private/token" | gh secret set AGENT_RUNNER_TOKEN
```

トークンをローテーションしたら、Secret も同時に更新する（[§3.2](#32-トークンの生成と保護引き継ぎ-2-高エントロピートークン)）。

### 7.4 手動起動（workflow_dispatch）

`main` 上で、人間が `job_type` にセレクターを文字列で指定し、`issue_number` に先頭ゼロなしの正の十進数を指定する。通常は工程名で既定を選ぶ。明示プロファイルは `工程@profile`、旧名は正本の `legacy` に登録した値を使う。

```bash
gh workflow run agent-runner-submit.yml --ref main -f job_type=code-review -f issue_number=48
```

### 7.5 ラベル付与（issues.labeled）

許可表にいる人間が、Issue に `agent:<selector>` ラベルを付けると投入される。手動起動と同じセレクターを使い、大文字小文字まで含めてラベルを正確に作っておく。

```bash
gh label create agent:code-review
```

```bash
gh issue edit 48 --add-label agent:code-review
```

- ジョブはラベルを自動で外さない。同じセレクターで別実行を投入するには、人間がラベルを外して付け直す（新しい run になる）。
- bot の操作、許可表にない人によるラベル操作、未登録・大小文字違いのセレクター、`main` 以外の ref は送信されない。表の欠落・形式異常・重複も拒否される。

### 7.6 受付・再送・失敗の扱い

- 冪等キーは `gh:<repository_id>:<event_name>:<run_id>:<selector>`。解決前の入力をキーの末尾に使うため、旧名でのキーは REQ-0003 と同じになる。内容は解決後の `type`・`params: {"issue_number": "N"}`・`workDir: "issue-N"` である。
- workflow は受付（`201`/`200`）の直後に成功で終わる。**workflow の成功はジョブの完了ではなく、投入枠の解放でもない**。ジョブ ID は送信ステップのログに出る `{"id":…,"state":…}` で確認する。
- 同じ run の Re-run は元の起動者本人に限り、現在の認可表で解決し直して同じキーで送る。受付済みで具体 type・Issue 番号・作業ディレクトリが同じなら `200` で既存 ID が返る。`issue-N` がリンクではない実体のディレクトリなら、受付後に片付けていても同じである（リンクの場合などは [§6.3](#作業ディレクトリが消えたあとの再送) を参照）。具体 type が同じまま定義のモデル・推論レベル・ダイジェストだけが変わっても既存ジョブを返す。切替で別の具体 type に変わっていれば `409` になり、旧セレクターを削除していれば送信前に拒否される。
- 新しい手動起動・ラベルの付け直しは新しい run なので、別のジョブとして受け付けられる。
- 認可で拒否されると、認可ステップが固定の分類だけを出して失敗し、送信は行われない: `unauthorized: ref|sender|actor|action|label|job_type|issue_number|allowlist|event|routes`。
- 送信の失敗は `submit` の終了コードと分類（[§6.6](#66-agent-runner-submit)）がそのまま workflow の失敗になる。`409` は失敗である。`submission_unknown` などで受付が不明なら、枠を閉じたまま元の世代で予約と受付結果を [§11.1](#111-設定の更新と-req-0003-からの移行) に従って照合する。同じ run の Re-run でも、未受付だった場合は新規に受け付けられる。ただし Worktree がなければ `400` で拒否される。
- 別の run の間で同じ外部イベントが重複して届くことは防がない（Phase 1 の対象外）。

### 7.7 クォータに達したときの明示切替

1. 投入枠の所有者が受付結果を照合し、先行ジョブの終端・子孫の停止・証跡受領・初期化を [§8](#8-投入枠と呼出元の受領1-件専有の運用) に従って済ませる。途中の副作用も確認する。
2. 同じ工程について、現在の `routes.tsv` で許可済みで、契約・クォータ・実効権限を確認した代替を選ぶ。例として Codex が上限に達した実装を Claude で別実行する場合、`implementation@claude` が `claude-implementation` に解決されることを確認する。使える代替がなければ枠を閉じて保留する。
3. 新しい予約で枠を確保し、解決後の `claude-implementation` を割当資料の `jobType` に記録する。新規 dispatch の `job_type=implementation@claude`、またはラベル `agent:implementation@claude` の付与のどちらか一方で、新しい run を起こす。同じ run の Re-run は受付照合用である。定常的な既定を変える場合は管理者が正本を更新し、§11.1 で切り替える。

## 8. 投入枠と呼出元の受領（1 件専有の運用）

配布構成では、CLI 専用 HOME・`CODEX_HOME`・`COPILOT_HOME`・`COPILOT_CACHE_HOME`・`AR_SLOT` を固定パスで使う。以下で「CLI 専用 HOME」の初期状態や初期化を扱うときは、導入した CLI の `CODEX_HOME`・`COPILOT_HOME`・`COPILOT_CACHE_HOME` も対象に含める。Copilot のジョブでは [§8.7](#87-copilot-のジョブで加える手順) の手順を加える。前のジョブの一時物や CLI の履歴が次のジョブから見えないように、**全定義・全入口を通じて、待機・実行中・結果の未受領を合わせて高々 1 件**だけを扱う「投入枠」で運用する。`serve` の直列ワーカーや Actions の `concurrency` は、結果の受領までを守らない。この運用は呼出元の責務である。

### 8.1 投入枠の所有者

- 投入枠の所有者は、呼出元の単一の管理者（または明示的に承認された単一の投入主体）とする。
- 手動起動・ラベル付与・Re-run・直接の `submit`・HTTP の**すべての入口**をこの主体に限る。次の依頼は、イベントを発行する前に、キューの外で保留する（ラベルを付けない・dispatch しない・`submit` しない）。
- 排他を保証できない配備では投入しない。

### 8.2 1 件の流れ

1. **枠を開く前の確認**: 待機・実行中のジョブがない（既知の ID を `GET /jobs/{id}` で確認する）。未処理の workflow run（実行待ち・実行中）や受付の成否不明のイベントがない。前のジョブの子孫プロセスが残っていない。`AR_SLOT/tmp` が空で専有されている。CLI 専用 HOME・`CODEX_HOME` が履歴のない管理済みの初期状態である。初回と再開時も同じ確認をする。
2. **予約**: 予約 ID を決め、対象 Issue・割当 Worktree（`AR_WORKTREES/issue-N`、対象 SHA・ブランチ）・読取資料を 1 件の予約に結び付ける。Actions の場合は現行の認可表でセレクターを照合し、具体 type を割当資料の `jobType` に記録する。`AR_SLOT/assignment/assignment.json`（plan-review では `plan.json` も）を置き、読取専用にする。
3. **投入**: 1 つの入口から 1 件だけ投入し、起動元の run ID と受付応答のジョブ ID を予約に記録する。
4. **終端と子の停止の確認**: `GET /jobs/{id}` が `succeeded`・`failed`・`canceled` のいずれかになり、子孫プロセスが残っていないことを確認する。
5. **受領**: ジョブ ID と対象 SHA で、`AGENT_RUNNER_DATA_DIR/logs/<id>.log`、実装の Worktree の差分、結合の `AR_SLOT/tmp` 内の証跡を、ジョブのツールから読めない保管先へ回収する（[§8.4](#84-終了報告の受領)）。
6. **登録**: 受領担当が、必要な必須検証を権限のある環境で完了し、commit・Push・子 PR・所定の Issue・PR への登録と読戻し、同じ SHA の `security.yml` の成功確認を行う（[§8.5](#85-登録と工程判定)）。
7. **初期化**: 受領を確認してから、当該実行の `AR_SLOT/tmp` の中身と割当資料を片付け、CLI 専用 HOME・`CODEX_HOME` から会話履歴・セッション・キャッシュ・自動再開状態を切り離して、管理済みの初期状態に戻す。承認済みの設定と CLI 自身の認証だけを分離して置き直し、退避先や認証はジョブのツールと子から読めないようにする。HOME 全体の一括削除や、ジョブ自身による掃除は求めない。
8. **次件の許可**: 1 に戻る。

受付の直後に workflow が終わっても、枠は解放されない。CLI の終了、取消、タイムアウト、再起動だけでも解放しない。

### 8.3 連続する 2 件の例

前件 A（`codex-implementation`、Issue 101）と後件 B（`claude-integration-test`、Issue 102）を続けて実行する例。どちらも `AR_SLOT/tmp` を使う。

| 時点 | 呼出元の操作 | 確認すること |
|---|---|---|
| t0 | §8.2 の 1 を確認し、予約 `r-A` と `assignment.json`（`jobType: codex-implementation`、`issueNumber: "101"`）を用意 | `AR_SLOT/tmp` が空、HOME・`CODEX_HOME` が初期状態 |
| t1 | A を dispatch。run ID とジョブ ID（例 `7`）を `r-A` に記録 | workflow は受付後すぐ成功するが、枠は A が専有したまま |
| t2 | B の依頼が来ても、ラベル付与・dispatch をしない（キューの外で保留） | キューに B がない |
| t3 | `GET /jobs/7` が終端になり、子孫プロセスがないことを確認 | `truncated: false`、終了報告の冒頭の判定と末尾の `報告終端` がある |
| t4 | ログ・Worktree の差分・`AR_SLOT/tmp` の証跡を、ジョブ ID 7・対象 SHA と照合して保管先へ回収。登録と読戻し | 回収した証跡の SHA-256 と長さを記録 |
| t5 | `AR_SLOT/tmp` の中身と `r-A` の割当資料を片付け、HOME・`CODEX_HOME` を初期状態に戻す | 前件の一時物・履歴が残っていない |
| t6 | 予約 `r-B` を用意して B を投入 | B の開始時の照合（空の `AR_SLOT/tmp` など）が成立する |

### 8.4 終了報告の受領

- ジョブは終了時に、標準出力へ Markdown の終了報告を出す。冒頭行は `判定: PASS` / `判定: REVISE` / `判定: ESCALATE` のいずれかで、工程・対象・実行 ID（`reservationId`）・対象 SHA・実施したコマンドと版・結果・未実施の理由・未登録の登録先・成果物の所在（必要なら SHA-256 とバイト長）・次の主体と再開条件を含む。Codex と Copilot の報告は末尾に `報告終端` を書く。Claude と Copilot の implementation-planning は計画 JSON を `-----BEGIN PLAN JSON-----` と `-----END PLAN JSON-----` の間に出す。
- ジョブは外部登録をしないため、工程 PASS を宣言しない。技術的な条件がすべて満たされても、冒頭は `判定: ESCALATE`（登録待ち）で、本文に `技術結果: 適合／工程状態: 未完了・登録引継ぎ` と書かれる。CLI の終了コード 0、受付の `200`/`201` は工程の判定ではない。Copilot はツールの実行が拒否されても終了コード 0 で終わることがあり、ジョブは `succeeded` になる。判定行と報告本文で確かめる。
- ログから原文や報告を取り出すときは、開始と終端の行、SHA と長さを照合する。
- **`truncated: true`、末尾の欠落、ログが読めない場合は、正式な登録をしない。** 保持している完全な成果物（Worktree の差分、`AR_SLOT/tmp` の証跡）を回収する。読取工程で欠けた場合は、副作用がないことを確認してから、新しく認可した run で、分割や短縮した出力を取り直す（同じキーで再送しても再実行されない）。
- 結果を受領する前に一時領域を消さない。秘密や生ログを Issue・PR に投稿しない。

### 8.5 登録と工程判定

- 受領担当は、対象 SHA と差分を照合し、ジョブで未実施の必須検証（例: Claude と Copilot の implementation-planning の計画検証と SHA 計算、オンラインが必要な検証、CI）を権限のある環境で完了する。
- 実装は受領担当が commit・Push・子 PR の作成または更新を行う。所定の Issue・PR へ登録して読み戻し、登録 URL と SHA を追記してから工程判定を更新する。
- 親 PR への登録は排他を保証して行う。人間の受入とマージは既存の規約どおりである。

### 8.6 停止条件と復旧

次の場合は、ジョブ自身が内容を開かず、検証・掃除をせずに `判定: ESCALATE` で止まる。呼出元は枠を開かない。

- 割当資料がない・読めない・必須項目が欠けている・作業ディレクトリや HEAD と一致しない（未準備・対象不一致）
- `AR_SLOT/tmp` が存在しない・シンボリックリンク・空でない（隠しファイルを含む）、専有や分離を確認できない（実装・結合）
- 共有 HOME の過去の状態が見える（分離不明）、依頼番号が正規の正十進数でない

受付後の応答喪失、異常終了、取消、タイムアウト、`serve` の再起動のときは:

1. 次件を止める（枠を開かない）。
2. 読めない・未受領の証跡を保全し、不足している証跡・識別子（予約 ID、run ID、ジョブ ID、SHA）・復旧の担当者を記録する。
3. 所有者が、投入元（未処理の run）・キュー・子プロセスの停止と受領状況を照合し、外部の副作用を確認する。欠けた結果は未完了として扱う。
4. 受付不明が解消し、終端・子の停止・受領を確認した後、一時領域と HOME・`CODEX_HOME` を初期化して §8.2 の 1 から再開する。別実行が必要と判断した場合は、新しく認可した run（新しいキー）で投入する。

### 8.7 Copilot のジョブで加える手順

**投入前**（§8.2 の 2 と 3 の間）: `serve` を停止した状態で、予約した type の管理設定を展開して `COPILOT_HOME/settings.json` に置き、[§4.9](#49-github-copilot-cli-の導入前提) の「配備時の照合」を行う。すべて成立したら `serve` をフォアグラウンドで起動して投入する。不成立・確認不能なら枠を開かない。

**終了後**: 成功・失敗・取消・期限切れ・状態不明のどの場合も、次の順序で行う。

1. ジョブの停止と子孫プロセスの終了を確認する。
2. 判定行と証跡を受領する（§8.2 の 5・6）。`COPILOT_HOME` の履歴には stdin の本文とツールの出力が平文で残る。一般のログや Issue・PR に転載しない。
3. 前件の状態を初期化する。

   | 対象 | 場所 |
   |---|---|
   | セッションと索引 | `COPILOT_HOME` の `session-state/`、`session-store.db*`（`-wal`・`-shm` を含む。取消や異常終了後に固定指示の本文を含む `-wal` が残り得る） |
   | CLI の設定とログ | `COPILOT_HOME` の `config.json`、`logs/`、`installed-plugins`、`settings.json.lock` |
   | キャッシュ | `COPILOT_CACHE_HOME`、CLI 専用 HOME の `.cache/copilot`、`.cache/Microsoft` |
   | 専用 tmp | `AR_SLOT/tmp` の中身。隠し項目を含めて空にする。`.claude`・`.mcp.json` などの例外は設けない |
   | CLI のセッション一時領域 | Linux では `/tmp/copilot-*`、macOS では `/private/tmp/copilot-*` 相当。所有者と作成時刻などから当該ジョブのものと確かめて回収する。他の利用者やプロセスのものを一括で削除しない |

4. 管理設定を復元し、内容と保護を照合する。
5. 残留がなく照合が成立したら次件へ進む。残留や帰属不明の項目があれば枠を開かず、[§8.6](#86-停止条件と復旧) に従う。

## 9. macOS launchd で常駐させる

`examples/launchd/com.example.agent-runner.plist`（ユーザー LaunchAgent）と `examples/launchd/agent-runner-serve.sh`（起動ラッパー）を使う。LaunchAgent は GUI ログインしたユーザーのドメイン（`gui/<uid>`）で動く。

### 9.1 配置

1. 配布物のマーカーを実パスに置き換える。ラッパーと plist は `/ABSOLUTE/PATH/agent-runner/…` という別系統のマーカーを使う。

| ファイル | マーカー | 置換先 |
|---|---|---|
| ラッパー | `token_file='/ABSOLUTE/PATH/agent-runner/private/token'` | `AR_HOME/private/token` |
| ラッパー | `runner='/ABSOLUTE/PATH/agent-runner/bin/agent-runner'` | `AR_PREFIX/bin/agent-runner` |
| plist | `ProgramArguments` の `/ABSOLUTE/PATH/agent-runner/bin/agent-runner-serve.sh` | `AR_PREFIX/libexec/agent-runner-serve.sh` |
| plist | `AGENT_RUNNER_DATA_DIR` の `/ABSOLUTE/PATH/agent-runner/data` | `AR_HOME/data` |
| plist | `AGENT_RUNNER_CONFIG` の `/ABSOLUTE/PATH/agent-runner/jobs.json` | `AR_PREFIX/etc/jobs.json` |
| plist | `StandardOutPath`・`StandardErrorPath` の `/ABSOLUTE/PATH/agent-runner/logs/…` | `AR_HOME/logs/stdout.log`・`AR_HOME/logs/stderr.log` |

   置換後に `grep -c '/ABSOLUTE/PATH'` で `0` を確認する。必要なら `Label`（`com.example.agent-runner`）を自分の逆ドメイン名に変え、ファイル名も同じ名前にする。
2. plist の `EnvironmentVariables` に、ジョブの CLI 用の非秘密の値（`HOME`=`AR_CLI_HOME`、`PATH`=`AR_PATH`、Codex を使う場合は `CODEX_HOME`）を加える。launchd が既定で設定する `HOME`・`PATH` に頼らない。**秘密（トークン・API キー）は plist に書かない。**
3. 事前に作っておくもの: トークンファイル（[§3.2](#32-トークンの生成と保護引き継ぎ-2-高エントロピートークン)）、`AR_HOME/logs`（ログの親ディレクトリ）、`AR_HOME/data`、`AR_PREFIX/etc/jobs.json`。
4. ラッパーが検査するのは、トークンファイルとその直接の親だけである（通常ファイル・リンク不可・サービス UID 所有・`0600`・リンク数 1・64 桁 16 進の 1 行、親はサービス UID 所有でグループ・その他に書込権限なし、macOS では ACL なし）。それより上のパスと実行ファイルは、信頼済みの固定絶対パスに置くこと（ラッパーは検査しない）。親ディレクトリは `0700` を推奨する（書込権限がなければ `0500` や setgid でも通る）。
5. plist を `~/Library/LaunchAgents/` に置き、構文を確認する。

```bash
plutil -lint ~/Library/LaunchAgents/com.example.agent-runner.plist
```

plist の主な設定: `KeepAlive` が `true`（終了すると launchd が再起動する）、`ExitTimeOut` が `30`（HTTP の drain 10 秒に子の回収と DB の終了処理の余裕を足した値）、`Umask` が `63`（8 進の `077`）。

> **Claude Code の定義について（運用上の制約）**: 配布のラッパーが環境に入れる秘密は `AGENT_RUNNER_TOKEN` だけで、`claude-*` が必要とする `ANTHROPIC_API_KEY` を渡す手段は含まれていない。plist に鍵を書くことは禁止である。このため、配布物のままの LaunchAgent では `claude-*` を有効にせず、フォアグラウンド起動（[§5.2](#52-起動)）で使う。LaunchAgent で鍵を渡す仕組みは提供しない（REQ-0003 で人間が現状の制約として確定）。Codex は `CODEX_HOME` の CLI 認証を使うため、この制約はない。`COPILOT_GITHUB_TOKEN` を必要とする `copilot-*` にも同じ制約があり、フォアグラウンド起動だけで使う（[§4.9](#49-github-copilot-cli-の導入前提)）。

### 9.2 起動・確認・停止

```bash
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.example.agent-runner.plist
```

```bash
launchctl print gui/$(id -u)/com.example.agent-runner
```

`AR_HOME/logs/stderr.log` に `serve_started` が出て、[§6.2](#62-生存確認-get-healthz) の生存確認が `200` になることを確かめる。

**通常の停止**は `bootout` で行う。launchd が `SIGTERM` を送り、`ExitTimeOut`（30 秒）の範囲で終了を待つ。`stderr.log` に `serve_stopped`（`result: ok`）が出ることを確認する。

```bash
launchctl bootout gui/$(id -u)/com.example.agent-runner
```

- `KeepAlive` が有効なので、プロセスを `kill` しても再起動される。止めるときは `bootout` を使う。
- `launchctl kickstart -k` は実行中のプロセスを強制終了して再起動する。実行中のジョブは中断され（再起動後に `interrupted`）、子孫が残ることがある。通常の停止や再起動に使わない。
- 停止・再起動は投入枠が閉じていて、待機・実行中のジョブがないときに行う（[§8](#8-投入枠と呼出元の受領1-件専有の運用)）。

### 9.3 起動失敗のループ

トークンファイルが欠けている・権限が広い・形式が不正だと、ラッパーは固定のメッセージ（`agent-runner launch: …`）を出して終了する。`KeepAlive` のため launchd は約 10 秒（既定の `ThrottleInterval`）ごとに起動を無期限に繰り返し、`stderr.log` に同じメッセージがたまる。気付いたら `bootout` し、原因を直してから `bootstrap` する。導入前に秘密ファイルを用意し、ログの委任（[§10.3](#103-ログの委任引き継ぎ-3)）も設定しておく。

## 10. 運用上の必須事項（REQ-0002 からの引き継ぎ 4 点）

### 10.1 OS ファイアウォールの併用（引き継ぎ 1）

`serve` は同時接続を 64 本に制限し、認証失敗を即時に切断する。それでも、同じホストに別の OS ユーザーがいる環境では、そのユーザーが接続枠を埋めて受付を妨げられる（`REQ-0002-RISK-01`）。**マルチユーザー環境では、送信側の UID でポートへの接続を制限する OS ファイアウォールを併用する。** 設定の適用は管理者が担当する。以下は例で、`8080` と UID は導入先の値に置き換える。

**macOS（pf）**: 既定の `/etc/pf.conf` は `set skip on lo0` でループバックを検査しない。ループバックのフィルタを有効にしたうえで、`user` 条件（送信側ソケットの所有者）で許可・拒否する。

```text
pass out quick on lo0 proto tcp from any to 127.0.0.1 port 8080 user 501 keep state
block return out quick on lo0 proto tcp from any to 127.0.0.1 port 8080
```

**Linux（iptables）**: `OUTPUT` チェーンで `owner` モジュールを使う（nftables では `meta skuid` で同じ条件を書ける）。

```text
iptables -A OUTPUT -o lo -p tcp -d 127.0.0.1 --dport 8080 -m owner --uid-owner 1001 -j ACCEPT
iptables -A OUTPUT -o lo -p tcp -d 127.0.0.1 --dport 8080 -j REJECT
```

確認: 許可した UID（サービス UID と runner）から [§6.2](#62-生存確認-get-healthz) が `200` になり、別の UID からの接続が HTTP の応答前に拒否されること。単一ユーザーのホストでは必須ではない。

### 10.2 高エントロピートークン（引き継ぎ 2）

[§3.2](#32-トークンの生成と保護引き継ぎ-2-高エントロピートークン) のとおり、`openssl rand -hex 32` で生成した値を保護したファイルに置き、`serve`（ラッパー）と runner の Secret で同じ値を使う。ローテーションは両方を同時に行う。

### 10.3 ログの委任（引き継ぎ 3）

`serve` のログは標準エラーへの JSON 行（`log/slog`）だけで、ファイルへの保存・ローテーション・レート制限は親に任せる。認証失敗などの拒否ログもアプリでは間引かない。ログの読み方は [§11.5](#115-ログから原因を調べる) にまとめてある。

- **macOS（launchd ＋ newsyslog）**: launchd は `StandardErrorPath` のファイルを起動時に開き、プロセスはそのファイル記述子に書き続ける。`serve` は `SIGHUP` やログの再オープンに対応していない（`SIGHUP` を受けると終了する）。newsyslog ではシグナルを送らない `N` フラグを使う。リネーム方式のローテーション後も、次に起動するまでは古いファイルに書き込まれる点に注意する。容量を確実に区切るには、投入枠が閉じているときに `bootout` → `newsyslog -F`（強制ローテーション）→ `bootstrap` の順で行う。`/etc/newsyslog.d/agent-runner.conf` の例（10 MiB で 7 世代、所有者と権限は導入先に合わせる）:

```text
# logfilename           [owner:group]  mode count size  when flags（AR_HOME は実パスに置き換える）
AR_HOME/logs/stderr.log  svc:staff   600  7     10240 *    N
AR_HOME/logs/stdout.log  svc:staff   600  7     10240 *    N
```

- **Linux（systemd ＋ journald）**: systemd のサービスで動かすと、標準エラーはパイプ経由で journald に送られるため、ファイル記述子の再オープンは不要である。保存容量は `journald.conf` の `SystemMaxUse` など、レート制限は `RateLimitIntervalSec`・`RateLimitBurst`（ユニット側は `LogRateLimitIntervalSec`・`LogRateLimitBurst`）で設定する。
- **ジョブログは別管理**: `AGENT_RUNNER_DATA_DIR/logs/<id>.log` はジョブごとに 1 MiB まで（超過分は捨てられ `truncated`）で、`serve` は削除しない。総量と保持期間は運用者が管理する。受領が終わる前のログは消さない。ログと `queue.db` には CLI の出力が残るため、サービス UID だけが読めるようにし、ジョブのツールからは読めないようにする（[§12](#12-導入先で確認する事項未検証事項)）。

### 10.4 RLIMIT_NOFILE と同時接続 64（引き継ぎ 4）

`serve` はファイル記述子を、待受 1、接続最大 64、SQLite の `queue.db`・WAL・共有メモリ、ジョブログ、子プロセスのパイプに使う。**`serve` を実際に起動する経路（launchd・systemd・端末）**で、ソフトとハードの `RLIMIT_NOFILE` に十分な余裕があることを確認する。目安は 256 以上である。

- Go 1.19 以降のプログラムは起動時にソフト上限をハード上限まで引き上げる（子プロセスには元のソフト上限を戻す）。そのため実効の上限は起動経路のハード上限で決まる。
- **Linux**: 実行中のプロセスで確認する。systemd では `LimitNOFILE=` で設定する。

```bash
grep 'Max open files' /proc/"$(pgrep -f 'agent-runner serve')"/limits
```

- **macOS**: launchd の既定値は `launchctl limit maxfiles`、プロセスあたりの上限は `sysctl kern.maxfilesperproc` で確認する。変える場合は plist に `SoftResourceLimits`・`HardResourceLimits` の `NumberOfFiles` を加える。使用中の数は `lsof -p <pid> | wc -l` で見られる。

## 11. 更新・再起動・復旧

### 11.1 設定の更新と REQ-0003 からの移行

設定変更、初回配備、REQ-0003 からの移行では、管理者が定義・認可表・スクリプト・workflow を同じ世代として扱う。CLI の版や実体を更新する場合も同じ閉鎖と再開の順序に従う。

1. **候補を用意する。** REQ-0003 からの移行では、旧 `jobs.json` の CLI 実体・Worktree 親・固定引数・環境許可・期限・固定指示を新しい正本と照合し、導入先固有の設定を対応する工程ベースに反映する。既存の `codex-code-review` などを維持する場合は、`allow` の具体 type を旧名と一致させ、`legacy` にそのセレクターからプロファイルへの対応を残す。旧 dispatch 入力と旧ラベルを継続できる。一部の CLI だけの導入では §4.2 に従って許可範囲を絞る。Copilot を使う場合は、同じ版の管理設定テンプレートと、その展開に使う実パスの対応も候補に含める。§4.3 で生成・照合し、同じ版の認可スクリプトと workflow を用意する。
2. **全入口を閉じて受付を照合する。** 枠の所有者が新規 dispatch・ラベル付与・Re-run・直接 `submit`・HTTP 投入を止める。既発行の Actions run が実行待ち・実行中のまま残っていないことと、各予約の受付結果を確認する。成否不明なら旧世代のまま元の run・送信ログ・元の冪等キーとキューを照合する。再送による照合が必要なら枠をその予約だけに専有させ、元の内容でのみ行い、新規に受け付けられた場合も受領まで追う。不明のまま世代を切り替えない。
3. **既存ジョブを受領する。** 待機・実行中がなく、各ジョブが終端で子孫も停止し、ログ・差分・証跡を受領済みであることを §8 に従って確認する。その後 `serve` を正常停止する。現行の定義・認可表（REQ-0003 では未配置の場合あり）・スクリプト・workflow と、変更するバイナリ・起動設定を、管理者が復旧用に一式保全する。Copilot を導入済みか、今回導入する場合は、[§8.7](#87-copilot-のジョブで加える手順) の終了後の手順を済ませたうえで、旧世代の管理設定も次のどちらかの形で保全する。
   - 現行の `COPILOT_HOME/settings.json` の内容と、リンク先、実体と全親ディレクトリの所有者・モード・ACL の記録。あわせて、復旧後のジョブで使う旧版のテンプレートと実パスの対応も残す。
   - 同じ内容・同じ保護で再展開できる資材（旧版のテンプレート、実パスの対応、上と同じ保護の記録）。

   旧世代に管理設定がない場合（初回導入など）は、「未配置」と記録する。保全先は、ジョブのツールから読み書きできない管理者の保護領域とする。保全した内容と現行の設定の一致、または未配置を確認できるまで、手順 4 に進まない。
4. **閉鎖のまま一式を入れ替える。** 管理者が候補の `jobs.json` を `AGENT_RUNNER_CONFIG` の参照先（本書では `/opt/agent-runner/etc/jobs.json`）、同じ候補の `routes.tsv` を `/opt/agent-runner/etc/routes.tsv` に配置する。認可スクリプトと適用先 `main` の workflow も同じ世代にする。起動設定の定義パスを合わせ、§3.1 の所有者と親ディレクトリを含む書込分離を確かめる。既存のデータディレクトリを引き継ぎ、キューと証跡を保つ。Copilot を使う場合や今回取り除く場合は、`serve` を停止したまま、旧世代の `COPILOT_HOME/settings.json` を稼働パスから外す。取り除く場合は未配置のままにする。使う場合は、管理設定を候補の世代に切り替える。最初のジョブが Copilot なら、その予約に合わせて展開し、[§4.9](#49-github-copilot-cli-の導入前提) の「配備時の照合」をすべて行う。予約がまだない場合や他の CLI のジョブが先の場合は未配置のままとし、最初の Copilot のジョブの投入前に [§8.7](#87-copilot-のジョブで加える手順) で展開と照合を行う。
5. **再起動して照合する。** `serve_started` と `GET /healthz` の成功、起動設定の定義パス、配備した定義・表の候補とのバイト一致、認可スクリプトと workflow の世代を確認する。配備時は各入口の認可先と候補の対応を照合し、予約がある場合は割当の具体 type も照合する（予約がない初回配備では [§8.2](#82-標準フロー) の予約後、[§8.7](#87-copilot-のジョブで加える手順) の投入前に照合する）。Copilot の管理設定が、手順 4 で照合した内容のまま、または意図した未配置であることも確かめる。枠・HOME・一時領域の初期化を確認した後、所有者が入口を再開する。
6. **途中で失敗した場合は旧版へ戻す。** 枠を閉じたまま `serve` を停止し、保全した定義・表・スクリプト・workflow と、変更したバイナリ・起動設定、Copilot の管理設定を旧世代へまとめて戻す。旧世代に認可表がなければ未配置へ戻す。キューと証跡は保持する。Copilot の管理設定は、`serve` を再起動する前に次のとおり戻して照合する。
   - 新世代で Copilot のジョブを実行していた場合は、先に [§8.7](#87-copilot-のジョブで加える手順) の終了後の手順を済ませる。
   - 旧世代に管理設定があった場合は、保全した内容・保護で復元または再展開する。手順 3 の記録との一致と、[§4.9](#49-github-copilot-cli-の導入前提) の「配備時の照合」のうち予約に依存しないパス・保護・可視性の項目を確かめる。予約に依存する項目を含む全項目は、次の Copilot のジョブの投入前に、旧版のテンプレートを使って §8.7 で照合する。
   - 「未配置」と記録した場合は、新世代の `settings.json` を取り除き、稼働パスに残っていないことを確かめる。

   その後に旧版を再起動する。管理設定（または未配置）を含む旧一式との照合と枠の確認がすべて済むまで、全入口を閉じたままにする。照合が不成立か確認不能の場合も再開しない。

定義は `serve` の起動時に 1 回だけ読む。定義ダイジェストには実行ファイルのリンクを解決した実体パスが含まれる。CLI 更新で実体が変わると、再起動前の受付が `500 definition_unavailable`、受付済みの実行が `failed`（`errorCode: definition_changed`）になることがある。CLI を更新するときは版・実体・管理 PATH 上の補助コマンド・固定 argv・実効権限を確認し直す。Copilot は `1.0.129` 以外の版では §4.9 と §12 の確認をやり直し、終わるまで有効にしない。失敗したジョブは外部への副作用を照合してから再実行を判断する。具体 type が同じ既存ジョブの再送と、別に実行するための新しい run・キーの使い分けは [§7.6](#76-受付再送失敗の扱い) を参照する。

### 11.2 再起動

`serve` を止める前に投入枠を閉じ、待機・実行中のジョブがないことを確認する。止めると実行中のジョブは取り消される（`shutdown`）。

### 11.3 強制終了後の復旧

- 起動時に、前回の `running` は `failed`（`interrupted`）になる。自動で再実行しない。
- `SIGKILL` などの後は、子孫プロセスが残って次のジョブと並行して動くことがある（`REQ-0001-RISK-01`）。再投入の前に OS 上の残留プロセス（例: `pgrep -f "$CODEX_BIN"`）と外部の副作用を確認する。
- [§8.6](#86-停止条件と復旧) の手順で、枠を開く前に清浄性を確認する。
- 同じ `AGENT_RUNNER_DATA_DIR` を別ポートの `serve` で開かない（`REQ-0001-RISK-02`）。

### 11.4 テンプレートを変更したとき（本リポジトリの保守）

`examples/workflows/`・`examples/jobs/`・`examples/launchd/` の YAML・JSON・シェルや、本書の §4.11 だけを変更する PR では、`go.yml` の `paths` に該当せず、Go の CI が自動では動かない。対象の ref で `go.yml` を `workflow_dispatch` で起動し、配布物と手順書のコマンドの恒久テストを確認する。

### 11.5 ログから原因を調べる

`serve` のログは、標準エラーに出る 1 行 1 件の JSON である。内部エラーの行では、`event`（何が起きたか）、`operation` または `reason`（どの操作・段階か）、`cause`（原因）を見る。対象のジョブが分かっている行には `job_id` があり、投入の応答の `id` と同じ値である。

たとえばジョブ 12 の行は、次のように取り出せる（launchd の場合）。

```bash
grep '"job_id":"12"' "$AR_HOME/logs/stderr.log"
```

```json
{"time":"…","level":"ERROR","msg":"job runner failed","event":"job_runner_failed","job_id":"12","error_code":"start_failed","cause":"start command: fork/exec /opt/example/bin/cli: no such file or directory"}
```

| 場面 | `event` | 見る項目 |
|---|---|---|
| 起動できない | `startup_failed` | `reason` が `listen_failed`（待ち受け）・`queue_open_failed`（データの保存先と DB）・`recover_failed`（前回のジョブの回収）・`assemble_failed`（組み立て）なら `cause`。`invalid_config` は `item`（変数名）、`invalid_job_definitions` は `detail` を見る |
| ジョブを起動できない、ジョブログを保存できない | `job_runner_failed` | `job_id`、`error_code`（`start_failed`・`log_io`）、`cause`。停止や取消が優先されて、ジョブの最終結果が別の分類になった場合も残る |
| 投入・照会・取消が `500`、または DB の競合・コミットの未確認で `503` | `http_dependency_failed` | `operation`（`enqueue`・`match_submission`・`get`・`cancel`・`validate_submit`）、`cause`。照会と取消では、ID が正しい形なら `job_id` |
| 定義の実行ファイルか基底ディレクトリが使えず `500` | `job_definition_unavailable` | `type`、`operation`（`validate_submit`）、`cause` |
| ワーカーが障害で止まった | `worker_fault` | `cause`。ジョブの取得後なら `job_id`。続けて `serve_fault`（`reason: worker_fault`）が出て `serve` も止まる。原因は `worker_fault` の行にだけ出る |
| DB の競合で、次のジョブの取得を見送っている | `claim_deferred` | `operation`（`claim`）、`cause`。再試行は自動で続き、解消すると `claim_resumed` が出る。間の繰り返しは記録しない |
| 取消の結果が不明で、状態の確認にも失敗した | `cancel_recheck_failed` | `operation`（`cancel_recheck`）、`job_id`、`cause` |
| HTTP の受付が異常終了した | `serve_fault`（`reason: http_serve_failed`） | `cause` |
| 停止時の後始末に失敗した | `http_close_failed`・`queue_close_failed`・`listener_release_failed` | `cause` |

- 失敗が重なると、`cause` に複数の原因が改行（JSON では `\n`）でつながって入る。
- `cause` は `serve` のログだけに出る。HTTP の応答、ジョブの `errorCode`、DB には入らない。
- 上の表にない失敗では `cause` は出ない。`nonzero_exit` と `timeout` はジョブログ（`logRef`）を見る。`definition_changed` と `invalid_workdir` は、定義と作業ディレクトリが投入時のままかを確かめる。`4xx` は応答の `code` で判断する。
- `logRef` の `logs/<id>.log` は、`AGENT_RUNNER_DATA_DIR` を起点とする相対パスである。起点は `serve` のログには出ないため、起動時の環境変数（launchd なら plist）で確かめる。

**外に出すとき**: `serve` のログには、トークン・`params`・標準入力・環境変数の値・冪等キーを出さない。一方、`cause` には絶対パスが含まれることがあり、利用者名やフォルダ構成が分かる。Issue・PR などに書くときは、ログをそのまま貼らず、必要な項目だけを抜き出して秘密や個人情報がないことを確かめる。パスは利用者名の部分だけを `<user>` に置き換え、起点が分かるように残す（例: `/Users/<user>/agent-runner/data`）。ジョブログには CLI の出力が残り、`envRedact` を指定していても秘密が混ざっている可能性があるため、投稿しない（[§4.10](#410-ジョブログに残さない値を指定するenvredact)・[§8.4](#84-終了報告の受領)）。

## 12. 導入先で確認する事項（未検証事項）

次の項目は、配布物の静的な検証やスタブでは証明できない。導入先の管理者または結合工程が確認する。確認できない形態の定義は有効にせず、採用するかどうかは人間が判断する。

| 区分 | 確認すること |
|---|---|
| GitHub（G07） | 専用の private 試験リポジトリでの実配車。Re-run 時の `vars` の再評価と `triggering_actor`、Secret の対象 ref の制限。実 `serve`／SQLite と接続した両入口で、初回 `201`・同一 run の再送 `200`（DB 1 件）・`409` と非認可で追加 0 件・受付直後の終了 |
| 操作手順（G08） | 本書の手順で build・生存確認・投入・照会・取消を再現する。macOS で `bootstrap`／`bootout`、`ExitTimeOut` 内の `serve_stopped` 成功ログ、子の回収を観測する。別 UID でのファイアウォール、ローテーション後のファイル記述子、実効 `RLIMIT_NOFILE` を確認する |
| CLI の実効境界（G09） | サービス UID で、CLI の実体・インタプリタ・補助コマンドが管理 PATH から解決すること。読取工程は製品を編集できない、実装は割当範囲だけ編集できる、結合は一時領域だけに書けて製品と Git 管理情報への書込が拒否される、無関係な外部通信・GitHub 操作が拒否されることを観測する。Claude は子・孫・子テストに鍵が見えないこと（**macOS は未観測**）。Codex は `writable_roots`・`exclude_*` の効果と、認証ストアがツールから読めないこと。サンドボックスが `AR_SLOT/tmp` に項目を作ると開始時の空確認が常に失敗する（安全側）ため、その有無も確認する |
| 読取の分離 | トークンファイル、`AGENT_RUNNER_DATA_DIR`（他ジョブのログと `queue.db`）、退避した証跡、SSH・GitHub・CLI の認証情報、私用ファイルが、ジョブのファイルツール・Bash・子プロセスから読めないこと。HOME・作業ディレクトリ・`envAllow` だけで隔離されたとみなさない。特に Codex の `read-only` サンドボックスは読取を制限しない |
| 連続 2 件（G09） | 同じ固定パスを使う 2 件で、前件の終端だけでは後件を投入しないこと。受領と初期化の後だけ後件を許すこと。前件の一時物・HOME・`CODEX_HOME`・`COPILOT_HOME` の履歴が後件から見えず、自動再開もないこと。未準備・非空・分離不明では副作用ゼロで `判定: ESCALATE` になり、前件の証跡が変わらないこと |
| Copilot の実効境界（REQ-0005 G05） | 非 root のサービス UID と版 `1.0.129` で確認する。<br>(1) 固定モデル・推論レベルが実際に使われ、GitHub 接続時も §4.7 のツールだけが提示される。<br>(2) 割当 Worktree で、7 工程の HEAD と `targetSha` が一致する。<br>(3) シェルと組込みツールの双方で、工程外の書込み・通信・秘密の参照が拒否される。Git 共通ディレクトリ・個別の gitdir・`.git`・`AR_TRUSTED` に書き込めない。<br>(4) 書込 2 工程の `apply_patch` が許可先だけを編集し、計画レビューの検証器が結果を返す。<br>(5) 書込 2 工程の子プロセスに Go の 8 項目が渡り、オフラインの Go・`golangci-lint` の検証と、Linux の cgo ビルド・`go test -race ./...` が成功する。`GOTELEMETRY` は `go env` では `local` と表示されるため、環境変数の値で照合する。<br>(6) 正常終了・異常終了の後に、前件の履歴と CLI の一時領域が次件から見えない。<br>**macOS（27.2.1）では `integration-test` 1 工程について `/usr/include` 不在下での起動・Seatbelt 書込拒否・Go 環境伝搬・`/private/tmp/copilot-<uuid>` を確認済み。導入先では全 7 工程通し、別 UID・ACL・リンク保護、オフライン lint、期限切れ後の履歴分離を確認する** |
| 認証と費用 | 各 CLI の実認証・実推論で有効なモデルと推論レベル、利用条件・外部送信・課金・クォータ到達時の挙動。承認されたアカウントだけを使い、秘密や私用 HOME を入力に混ぜない |
| `claude-sub`・`codex-sub` の実効境界と実認証（G05・G06） | macOS 手動 `serve` での、普段の HOME・`/Library/Keychains`・`AR_HOME`・`AR_SLOT/output` の読取遮断、専用ホームと認証の保護先の相互遮断、専用 `HOME` での Git・Go の警告、hook/MCP/自動読込の抑止、無認証負例（代替経路 0 件）、同じ `serve` での交互実行と子の環境変数、実推論での結果 v1 スキーマ受理と割当照合（[§4.11](#411-サブスクリプション専用ログイン定義claude-subcodex-subの導入と自己確認) の手順 6 に従い確認） |

**Copilot の確認済みの範囲**: Linux で、認証なしの起動とループバックのモックに対する 7 工程の境界・オフライン Go/lint・次件分離を実測済み。さらに macOS 27.2.1 で、最小権限 fine-grained PAT による `gpt-6.2-sol`・`medium` 実推論、`apply_patch`・Go 環境伝搬・Seatbelt 書込/通信拒否・`/private/tmp/copilot-<uuid>`（`integration-test` 1 工程）を確認した。導入先ごとの契約・課金・全 7 工程通し・別 UID 配置での確認の代わりにはならない。記録は [配布プロファイルの README](../examples/jobs/README.md) から参照できる。

**Copilot の確認が不成立・実行不能のとき**: 該当する工程（共通の境界なら全工程）を有効にせず、[§4.2](#42-導入先の正本を準備する) の手順で正本から取り除く。CLI の版・OS・工程・期待と観測の差・未確認の範囲を記録し、`判定: ESCALATE` として人間と計画の担当へ引き継ぐ。Go の環境が子に渡らない場合も、`envAllow` を広げて代替しない。供給経路の再計画と再レビューを待つ。

導入時に一般的に起きうるリスク:

- 通信が切れると受付の成否が分からない。新しい run で送ると別のジョブになる。元の run と内容を照合してから判断する。
- 同じ UID の侵害、共用のホストや runner、信頼できない workflow への runner の割当は、既存の信頼境界を越える。ラベルだけで runner を守れない。
- 投入枠の運用（全入口の一元化、受付・子の停止・受領・初期化の確認）を担保できない導入先では、枠を開かない。
