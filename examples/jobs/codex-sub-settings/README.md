# Codex 専用環境の管理設定例

[配布定義](../codex-sub.json)は Codex CLI 0.174.0 の実体を直接起動します。実装は `implementation`、レビューは `code-review` の権限を固定引数で選びます。[設定例](config.toml)は専用の `CODEX_HOME/config.toml` に置く管理者向けテンプレートです。導入先で正本と管理設定を揃え、実効分離を確認してから有効にします。

- `/ABSOLUTE/PATH/TO/codex-sub` は CLI 実体の絶対パスに、`CODEX-CLI-RELEASE` は同じ版の実体・補助プロセスの読取が必要な管理パスに展開します。CLI 更新時は実体・補助プロセスの版と配置、許可ルートを照合し、正本と設定を更新して生成結果と実効制限を再確認します。
- `ASSIGNED-WORKTREE` は割当の正規化済み絶対パス、`EDIT-SCOPE` はその内側の承認済みのファイルまたはディレクトリです。書込先は必要なものだけを個別に設定します。Worktree を切り替える場合は、投入前に設定と割当を一致させます。`ASSIGNED-GITDIR` は当該 Worktree の Git 管理ディレクトリ、`GIT-COMMON` は Git の共通ディレクトリです。必要な Git 情報のみを読取許可し、読取対象に資格情報がないことを確認します。設定例のランタイム読取先と `:minimal` の有効範囲も導入先で確認します。
- `AGENT-RUNNER-TRUSTED` は管理ツールと読取専用の Go モジュールキャッシュを配置するパスです。[T01 のスキーマ](../result-v1/result.schema.json)を直下の `result-v1/result.schema.json` に管理者が配置します。PATH 上のツール実体・リンク先と必要なランタイムを照合します。
- `AGENT-RUNNER-SLOT` は Worktree 外の固定枠です。`assignment` は読取専用、`tmp` は対象の実装だけ書込可能にします。結果の親 `output` は CLI 本体が最終応答を書き込めるようにし、子コマンドと組込ツールからの読書きは拒否します。全入口で1件を専有し、終端後の回収は [受領契約](../result-v1/README.md#呼出元での受領)に従います。
- 明示拒否する `USUAL-HOME`、`CODEX-SUB-HOME`、`CODEX-SUB-CODEX-HOME`、`RUNNER-STATE`、`RESULT-ARCHIVE` は導入先の保護領域に置き換えます。専用の二つのホームには `serve` の環境と同じ絶対パスを指定します。許可パスは保護領域や共有 tmp と重ならない専用配置にします。
- `shell_environment_policy.set.HOME` は、Codex が起動するコマンドの `HOME` を専用の `CODEX-SUB-HOME` に固定します。読取拒否の指定にも同じ絶対パスを使います。専用 `HOME` は空に保ちます。設定ファイルがあると、Git や Go が読取を試みて sandbox の拒否による警告が出るためです。
- 既存定義と異なる専用 `HOME` と `CODEX_HOME` で新規 ChatGPT ログインを行う構成です。専用ファイルに保存したログインだけを使用し、超過課金無効を前提とします。既存の認証ファイルは複製せず、API キーは渡しません。旧定義と切り替える際は単一の手動 `serve` を停止し、対象に合わせた環境と設定で起動し直します。
- 専用 `CODEX_HOME` に保存済みのログインがない状態で起動すると、CLI は API キーの経路へ資格情報なしの推論要求を送り、`401 Unauthorized` で失敗します。投入前に、専用 `CODEX_HOME` に保存済みのログイン（`auth.json`）があることを、内容を読まずにファイルの有無だけで確認します（例: `test -f "$CODEX_SUB_CODEX_HOME/auth.json"`）。ない場合は投入せず、手順に従って専用ログインをやり直します。
- 両権限ともレガシー sandbox 設定や `--sandbox` を併用しません。`:workspace` を継承せず、`:tmpdir` と `:slash_tmp` を書込許可に加えません。Go・Git の子プロセス環境は管理設定で固定します。Git の一時領域に関する警告は終了値と HEAD・必要出力で評価します。Codex CLI 0.174.0 では、明示拒否がないと両権限で `/var/tmp`（実体は `/private/var/tmp`）に書き込めたため、両方を明示拒否します。macOS の `/usr/bin/git` は Command Line Tools を呼び出す中継役のため、`/Library/Developer/CommandLineTools` を読取だけ許可します（書込は許可しません）。`xcode-select -p` がこのパスを指すことを導入先で確認し、別の場所を指す場合は投入を保留します。
- OS と CLI の有効な制限を両方確認します。作業範囲外・Git 管理領域・共有 tmp の書込拒否、設定・専用および普段の資格情報・結果枠・過去の結果・runner データの遮断、ツール通信の拒否を確認します。特に、プロジェクトを信頼済みにする設定や未承認の管理設定、hooks、MCP、プラグインが有効でないことを確認します。導入固有の実効境界を確認できない場合は投入を保留します。

CLI 代役の恒久テストは固定引数、限定した起動環境、失敗コードの伝達を確認します。実 CLI の認証欠如・無効時の診断と代替経路の有無は、実際の資格情報を使わない隔離環境で G05 にて確認します。実 CLI が結果 v1 の `pattern` と `anyOf` を含むスキーマを受理し、最終ファイルに適合する結果を返すことは G06 の観測点です。
