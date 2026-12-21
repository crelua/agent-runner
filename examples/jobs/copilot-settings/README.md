# Copilot CLI 1.0.129 の工程別管理設定

単一投入枠の呼出元は、予約した具体的な job type と割当資料の `jobType` を照合し、一致した type からテンプレートを選ぶ。

| job type | テンプレート | 読取専用 | 読書き |
| --- | --- | --- | --- |
| `copilot-pre-investigation`、`copilot-implementation-planning`、`copilot-plan-review`、`copilot-code-review`、`copilot-security-audit` | `read-only/settings.json` | cwd、assignment、trusted | なし |
| `copilot-implementation` | `implementation/settings.json` | assignment、trusted | cwd、専用 tmp |
| `copilot-integration-test` | `integration-test/settings.json` | cwd、assignment、trusted | 専用 tmp |

`<trusted>` は管理者所有で、全工程で OS からも書込不可にする（REQ-0005-PR06）。共有の読取用テンプレートで `copilot-plan-review` が `development-workflow/` の検証器とスキーマを読めるようにする。書込系 2 工程は `gomodcache/` を読み、Go のビルド・lint キャッシュと一時ファイルを専用 tmp に書く。trusted には公開可能な承認済みの検証資材だけを配置する。

## 配備時の照合

- 待機中・実行中・未受領のジョブがないことを確認し、runner 停止中に、パス値を JSON 文字列として絶対実パスに展開する。`<cwd>` は予約された Worktree、`<slot>` は `AR_SLOT`、`<trusted>` は `AR_TRUSTED` に対応する。`<cli-home>` はジョブに渡す CLI 専用 HOME、`<copilot-home>` は固定 `COPILOT_HOME`、`<runner-private>` は runner の秘密・データ・ログの管理領域 (`AR_HOME`)、`<managed-settings>` は管理設定の実体を置く保護領域とする。
- 展開後の設定を固定 `COPILOT_HOME/settings.json` へ配備する。read-only の tmp と共通の拒否パスを許可先と重ねない。他枠・他 Worktree・認証や退避した履歴が許可先やそのリンクから参照可能にならない配置にする。設定の内容、参照先、全親ディレクトリの所有者・モード・ACL、リンクとその置換可否を照合する。設定ファイルやリンク先を管理者所有にするだけでは、書込可の親での置換を防げない。
- シェルは固定 `--sandbox` と設定を使う。組込みのファイル操作には別途、投入側のツール制限と OS の権限・配置で同じ境界を確保する。assignment、trusted、結合用製品ツリー、Git 管理情報の書込保護も OS で確認する。
- 工程・所有権・保護・ポリシーのいずれかを照合できなければ投入を保留する。G01 は配布テンプレートを静的に照合する。G05 で対象ホスト上のシェルと組込み操作の実効境界、Go 環境 8 項目とオフライン検証、終了・異常終了後の履歴分離を確認できるまで、該当構成の有効化を保留する。
