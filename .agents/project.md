# プロジェクト固有規約

## 1. 対象と目的

- 対象リポジトリ: `crelua/agent-runner`
- 指定された非対話の工程（AI CLI・生成ジョブ・コマンド）を、重複なく・安全に・確実に実行管理する独立したローカル実行ランナーを開発する。
- `dock` 本体への依存を持たせず、将来 `dock Core` から組み込み・利用可能な構造を目指す。
- 共通規約は `AGENTS.md` および `docs/` 配下の関連規約に従う。

## 2. 設計方針の要点（詳細は `docs/architecture.md`）

- Go による OS 非依存の単一バイナリ（フォアグラウンド起動の `agent-runner serve`）。
- 起動管理・常駐化・自動再起動・ログ保存／ローテーションは OS（`launchd` / `systemd`）や親プロセス（`dock` / 端末）へ委任し、アプリ内でデーモン化しない。
- Phase 1 は `127.0.0.1` ローカル HTTP 受付 ＋ SQLite 永続 Queue ＋ 直列ワーカー（1 本）＋ 許可リスト型の非対話キック層に集中する。
- 本体へ GitHub・動画・記事などの領域固有知識を持ち込まない（self-hosted runner トリガーや工程定義は外側として連携する）。
- 壁打ち AI（対話セッション）、GUI、汎用ワークフローエディター、動的プラグインロード、AI モデル自動選択は対象外とする。

## 3. 設計資料・開発環境

- 基本設計: `docs/architecture.md`
- 個別詳細設計、ディレクトリ構成、依存ライブラリ等の確定事項は、承認済みの実装計画および関連資料に従う。存在しない設計資料を既存仕様として扱わない。

### 3.1 Go コーディング規約と必須検証

- 共通コーディング規約に加え、Go 固有の技術別規約として `docs/go-coding-guidelines.md` を採用する。コメント言語（日本語統一）、構造化、テスト粒度などの明示事項は同規約に従う。
- 外部参照として [Google Go Style Guide](https://google.github.io/styleguide/go/) の Guide・Decisions を基礎とし、Best Practices および [Uber Go Style Guide](https://github.com/uber-go/guide/blob/master/style.md) を推奨事項として参照する。確定した設計・安全性制約および `docs/go-coding-guidelines.md` を外部ガイドより優先し、矛盾は報告する。
- Go コードを含む実装では、リポジトリルートで §3.2 に定めるローカル必須検証（対象確認、通常ビルド、配布ビルド、`-race` テスト、`golangci-lint config verify`、`golangci-lint run ./...`）を実行する。`govulncheck ./...` はローカル必須検証には含めず、CI 自動実行（§3.2・§5 参照）とする。既存の計画上の検証（`.github/workflows/plan-validator.yml` 等）も維持する。ツールのバージョン・実行環境・コマンド・結果を報告し、未実行や失敗を PASS としない。
- 設定はルートの `.golangci.yml` を使用する（`golangci-lint` v2 形式）。`gocognit` は可読性・保守性向上を目的とし、数値を下げるためだけの無意味な分割・抽象化を禁止する。正当な制約により例外が必要な場合のみ、理由付きの対象箇所限定 `//nolint:gocognit` をレビュー承認のうえ許容する。

### 3.2 固定ツールチェーン・検証環境・CI

ローカル開発環境（macOS）と Linux CI で同一のツールバージョン・検証条件を用いる。

| 項目 | 固定値・設定 | 備考 |
|---|---|---|
| Go モジュール | `github.com/crelua/agent-runner` | `go.mod` |
| `go` ディレクティブ | `go 1.26.0` | `go.mod`（純 Go SQLite ドライバ `modernc.org/sqlite` の要件に対応） |
| 基準 Go ツールチェーン | `go1.27.5`（`1.27.5`） | ローカル・CI 共通（`go.mod` の `toolchain go1.27.5` と一致させる） |
| `golangci-lint` | `v2.16.0`（Go `1.27.5` でビルド） | モジュールの `go` ディレクティブ以上の Go でビルドされたバイナリが必要 |
| `govulncheck` | `v1.11.0`（Go `1.27.5` でビルド） | `golang.org/x/vuln/cmd/govulncheck@v1.11.0`（CI 自動実行・ローカル必須検証非包含、§5 参照） |
| Go 用 CI | `.github/workflows/go.yml` | Linux ホステッド（`ubuntu-latest`）、`permissions: contents: read`、実データ・トークン不要 |
| セキュリティ CI | `.github/workflows/security.yml` | Linux ホステッド（`ubuntu-latest`）、`permissions: contents: read`、Secrets 不使用、PR/push Go 関連パス＋週次 `schedule`＋`workflow_dispatch` |
| 既存計画検証 CI | `.github/workflows/plan-validator.yml` | 既存条件を維持し、変更・緩和しない |

- **同一条件の `golangci-lint` 導入手順（ローカル・CI 共通）**:
  - 基準ツールチェーン Go `1.27.5` を用いて `GOTOOLCHAIN=go1.27.5 go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0`（必要に応じて `GOBIN` を指定）でビルドする。
  - 導入後に `golangci-lint --version` で `version 2.16.0` かつ `built with go1.27.5` であることを確認する。
- **同一条件の `govulncheck` 導入・確認手順（CI 自動実行・参照用）**:
  - 基準ツールチェーン Go `1.27.5` を用いて `GOTOOLCHAIN=go1.27.5 go install golang.org/x/vuln/cmd/govulncheck@v1.11.0`（必要に応じて `GOBIN` を指定。CI では `GOTOOLCHAIN=local` で固定 Go `1.27.5` を使用）でビルドする。
  - 導入後に `govulncheck -version`（`Go: go1.27.5` および `Scanner: govulncheck@v1.11.0`）および `go version -m <govulncheckバイナリ>`（バイナリのビルド Go バージョンが `go1.27.5` であること）を確認する。
- **必須検証コマンド（リポジトリルートで実行）**:
  1. 検査対象パッケージ確認: `go list ./...`（実パッケージが存在することを確認し、対象なしによる偽合格を避ける）
  2. 通常ビルド: `go build ./...`
  3. 配布ビルド（CGO 無効）: `CGO_ENABLED=0 go build ./...`
  4. テストおよび競合検出: `go test -race ./...`（`-race` は対応するネイティブ環境で実行し、配布ビルドの `CGO_ENABLED=0` と分離する）
  5. lint 設定検証: `golangci-lint config verify`（外部ホストからスキーマを取得するため、スキーマ取得および依存モジュール取得が可能な環境で実行する）
  6. 静的解析: `golangci-lint run ./...`
  - `govulncheck ./...` は上記ローカル必須検証コマンドには含めず、`.github/workflows/security.yml` による CI 自動実行（§5 参照）とする（`vuln.go.dev` へ到達できない隔離実行環境で通常開発の必須検証が詰まるのを防ぐため）。
- **`.github/workflows/security.yml` のマージ条件（手続き上の運用ゲート）と外部 DB 起因検出時の運用**:
  - **適用範囲**: `security.yml` の成功（既知脆弱性ゼロ）をマージ条件とする対象は、`security.yml` の `paths` フィルタ（`**/*.go`、`go.mod`、`go.sum`、`cmd/**`、`internal/**`、`.github/workflows/security.yml`）に該当してワークフローが起動する PR（Go 関連パスまたは `.github/workflows/security.yml` を変更するタスク PR、およびそれらを含む統合 PR）に限定する。文書のみの変更 PR（例：`docs/` のみ変更 PR 等）のように `security.yml` が起動しない PR は対象外とし、`workflow_dispatch` の強制は行わず通常の並列マージを妨げない。
  - **強制手段**: `security.yml` の成功は、GitHub の必須ステータスチェックでは強制せず、マージ実行者（呼び出し元・人間）が該当 PR で確認する手続き上のマージ条件（運用ゲート）として運用する。`paths` フィルタにより起動しない PR があり、必須チェックにすると当該 PR がマージできなくなるためである。`main` の保護（§4）とは別に扱う。
  - **外部 vuln DB 更新起因の検出時運用**: コード変更と無関係な外部 vuln DB（`vuln.go.dev`）更新起因で既知脆弱性が検出された場合は、無断で検査条件やチェック設定を緩和・除外したり、`go.mod` の `toolchain` や依存モジュールを更新したりせず、検出詳細（脆弱性 ID・対象パッケージ／標準ライブラリ・影響範囲・CI 実行結果 URL 等）を記録して人間判断（Go toolchain／依存更新、またはリスク受容判断）へ `ESCALATE` し、承認を経て解消する。
- **Go toolchain 更新手順（同期更新）**:
  - 基準 Go toolchain を更新する場合は、以下の対象を同一変更で同期して更新する。
    1. `go.mod` の `toolchain`（および必要に応じ `go` ディレクティブ）
    2. `.github/workflows/go.yml` の `GO_TOOLCHAIN_VERSION`
    3. `.github/workflows/security.yml` の `GO_TOOLCHAIN_VERSION`
    4. `.github/workflows/release.yml` の `GO_TOOLCHAIN_VERSION`
    5. `.agents/project.md` §3.2 の固定ツールチェーン表および各ツール導入・確認手順内の Go バージョン表記
    6. `golangci-lint` および `govulncheck` のキャッシュキー（`go.yml`・`security.yml`・`release.yml` ともキャッシュキーに `GO_TOOLCHAIN_VERSION` を含めており、更新により新 Go 版で再ビルド・バージョン検証されること。必要に応じてツールバージョン自体も更新・検証する。`govulncheck` の版は `security.yml` と `release.yml` の `GOVULNCHECK_VERSION` を一致させる）
- **運用制約・記録事項**:
  - 共有 CI（`.github/workflows/go.yml`、`.github/workflows/plan-validator.yml`、`.github/workflows/security.yml`）および `.golangci.yml` の規則を緩和しない。
  - 検証報告には、使用した `go version`、`golangci-lint --version`、実行環境（OS/アーキテクチャ）、コマンド、結果および CI 実行結果への参照を記録し、ローカルと CI の乖離を識別可能にする。
  - `govulncheck ./...`、`gosec ./...` 等の定期セキュリティ監査は §5 に従う。

## 4. 作業環境と Git 運用

- `AGENTS.md` の専用 Worktree 規約および `docs/git-github-operations.md` に従う。
- `main` は GitHub のルールセット `protect-main` で保護する。変更は規約・文書の整備を含めて必ず PR を経由し、直接プッシュ・強制プッシュ・ブランチ削除は行わない（管理者にも例外を設けない）。
  - 必要な承認数は `0` とする（単独の保守者が自身の PR を承認できないため）。`main` へのマージに人間の明示的な承認を要する規則（`AGENTS.md` §8）は変わらない。
  - ルールセットの変更・無効化は、ユーザーの承認を得て行う。
- 正式な開発は要求 Issue・親 PR を起点とした共通開発ワークフローに従う。
- 要求 ID は、Google Drive のスプレッドシート「agent-runner 要求管理」（要求管理表）で採番・管理する。URL・ファイル ID はリポジトリに記載しない。
  - 要求管理表を参照できない環境では、Issue 等から番号を推測して採番せず、人間に確認する。
- Worktree の具体的な配置・命名・管理方法は呼び出し元の指定を優先する。

## 5. セキュリティ・成果物

- **基本信頼境界**: 単一ローカルユーザー権限・`127.0.0.1` 閉域受付を前提とする。同一ユーザーによるホスト／プロセス／OS 標準基盤の侵害・差し替えは信頼境界外とする。
- **通常開発の防御対象**: 宣言された信頼境界内の `TL2`〜`TL5` 構造ルートゼロ（`docs/coding-guidelines.md` §6.2 準拠）。特に許可リスト外の任意コマンド実行・シェル展開（`TL4`）および秘密情報露出（`TL3`）を構造で遮断する。
- **リスク受容台帳**: `docs/security-risk-register.md`
- **セキュリティ監査ツール（Go）**: `govulncheck ./...`（`.github/workflows/security.yml` で PR/push Go 関連パス・週次 `schedule`・`workflow_dispatch` にて自動実行。`paths` フィルタ該当起動 PR に対する手続き上のマージ条件および外部 DB 起因検出時の `ESCALATE` 運用は §3.2 に従う）、`gosec ./...`（導入後）、`go test -race ./...`、外部入力境界の `go test -fuzz`
- 認証情報（ローカル API トークン、GitHub 認証情報等）を AI への入力、子プロセス環境変数（Allowlist 外）、リポジトリ、ログへ露出させない。
- 成果物は共通規約に従い Issue・PR に記録する。外部エビデンスの保存先・保持は第6節に従う。

## 6. エビデンス・開発資料管理

### 6.1 保存先の判断

- 確認結果、判断根拠、テスト結果の要約は Issue・PR コメント等に記録する。コードは対象リビジョンのパーマリンク、CI 結果は実行結果への参照を使用する。
- GitHub で十分な証跡を残せる場合は GitHub を優先する。
- 大容量ログ、スクリーンショット、操作動画、外部資料など、容量・形式・公開範囲の点で GitHub に適さない証跡のみ Google Drive に保存する。機密資料は保存・送信が許可され、アクセス権限が適切な場合に限る。
- 作業途中の一時ファイルはローカルで扱い、原則保管不要とする。再開に必要な実行履歴は一時ファイルと区別する。
- 必要な証跡は各工程の SKILL・実装計画に従う。工程ごとの Drive 保存を一律に義務付けない。

### 6.2 Google Drive

Google Drive API を利用する。開発資料ルートのフォルダ ID は実行時の明示指定を優先し、未指定の場合は環境変数 `AGENT_RUNNER_DEVELOPMENT_FOLDER_ID` から取得する。実際の ID、認証情報、個人のローカルパスはリポジトリに記載しない。接続設定は実行環境側で管理する。

| 工程 | ルート直下のフォルダ |
|---|---|
| 要求 | 00_要求 |
| 事前調査 | 01_事前調査 |
| 実装計画・計画レビュー | 02_実装計画 |
| 実装 | 03_実装 |
| コードレビュー | 04_コードレビュー |
| 結合テスト | 05_結合テスト |
| 受入確認 | 06_受入確認 |

保存先：`{工程フォルダ}/エビデンス/{issue}/{execution_id}/`。issue は要求 Issue 番号、execution_id は実行 ID とする。工程フォルダは事前に用意し、下位フォルダは必要時に作成する。既存フォルダを確認し、重複作成や過去の証跡の上書きを避ける。

### 6.3 保存・参照・保持

- Drive に保存した場合は Issue・PR 等の報告に確認内容と権限上適切な参照先を記載する。工程担当 AI と呼び出し元の記録責務は共通規約に従う。
- 認証情報を含めず、機密情報のアクセス権限を確認する。フォルダ ID の指定はアクセス制御の代替ではない。
- Drive 保存が必要な場合に設定が不正・未設定、アクセス・保存に失敗したときは報告し、別の保存先に黙って切り替えない。必須証跡の保存失敗は未完了として扱う。
- 保持期間は未確定。承認された保持・削除方針が定まるまでは独断で削除しない。
- 手動・自動実行で同じ基準を適用する。
