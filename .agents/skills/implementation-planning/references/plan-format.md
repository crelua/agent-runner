# 計画JSON v1

正本は実装計画Issue本文のJSON。保存時は対象リビジョンと原文のSHA-256を記録し、旧版を追跡可能にする。機械検証は保存する原文に対して実行する。担当AIは登録後にJSON原文を読み戻し、検証時のSHA-256と一致することを確認する。

スキーマ: `tools/development-workflow/schemas/plan.schema.json` (JSON Schema 2020-12)。検証器: `tools/development-workflow/scripts/validate-plan.py`。

Python 3 と jsonschema 4.x が必要。既存の承認済み環境を使用し、未承認の依存導入は人間に確認する。実行例（リポジトリルート）:

    python3 tools/development-workflow/scripts/validate-plan.py PLAN.json

終了コード0は成功、1は不適合、2は実行不能。出力のrevision・sha256・結果を報告する。機械検証は設計の妥当性や外部参照の有効性、人間承認を保証しない。

タスク展開はtasksの各要素を起点に、designIds、acceptanceIds、testGroupIdsで該当要素を抽出する。共通の要求参照・計画リビジョン・ベースラインを付与し、依存先はIDで関連付ける。AIによる再解釈を行わない。Markdown変換は `tools/development-workflow/scripts/generate-issues.py` を使用する。起票と計画確定は呼び出し元（単独実行時は task-expansion SKILL）の責務とする。

タスク分割は実装計画SKILLの4.4に従う。各tasks要素のoperation・purpose・scope・designIds・completionCriteria・testGroupIdsで主責務と独立した完了条件を示す。perspectivesのP12のevidenceに分割候補と採否、例外的な統合の比較・具体的理由を記録する。依存関係は既存のstartAfter・mergeAfter等に記録し、統合の代替として検討する。スキーマへの項目追加は不要であり、責務分割の妥当性は意味上のレビュー対象とする。

空配列は該当なしの場合に使用し、scopeのnotApplicableReasonや観点別根拠で理由を示す。未確認事項はopenItemsに記録する。approvalRequestsは承認済みとみなさない。再計画時はreplanに旧版と影響評価を記録する。`testGroups` の `method`・`environment`・`data` は 1〜2 文の要約（例：`go test`、`t.TempDir()` で隔離）にとどめ、具体的なコマンド列・ハーネス内部構造・全ケース列挙（How）を書き込まない。観点IDの網羅、意味上の整合性、実行可能性は計画担当と計画レビューで確認する。
