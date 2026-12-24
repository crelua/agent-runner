# 結果 v1 と固定枠の受領例

[`result.schema.json`](result.schema.json) を Codex の `--output-schema` と Claude の `--json-schema` に渡します。Codex は `--output-last-message` で v1 オブジェクトをファイルに書き出します。Claude は固定ラッパーが非対話の JSON stdout を回収します。Claude のファイル全体を成功外包として読み、`type=result`、`subtype=success`、`is_error=false` を確認した上で `structured_output` を使います。

| selector | 具体 `jobType` | 結果の `stage` |
| --- | --- | --- |
| `implementation@codex-sub` | `codex-sub-implementation` | `implementation` |
| `code-review@codex-sub` | `codex-sub-code-review` | `code-review` |
| `implementation@claude-sub` | `claude-sub-implementation` | `implementation` |
| `code-review@claude-sub` | `claude-sub-code-review` | `code-review` |

## 割当資料

呼出元が固定絶対ルート `SLOT` の `assignment/assignment.json` に置き、ジョブには読み取りだけを許します。以下は再レビューの例です。

```json
{
  "reservationId": "r-example-001",
  "jobType": "claude-sub-code-review",
  "issueNumber": "140",
  "workDir": "issue-140",
  "targetSha": "0123456789abcdef0123456789abcdef01234567",
  "preparedScope": "子 PR の指定差分と G01 の検証記録を確認する",
  "checks": [
    {"checkId": "review", "content": "指定差分の確認", "owner": "job"},
    {"checkId": "ci", "content": "後続 CI の確認", "owner": "caller"}
  ],
  "priorFindings": [
    {"id": "F1", "location": "internal/runner/runner.go", "severity": "blocking", "content": "前回の指摘の内容"},
    {"id": "F2", "location": null, "severity": "advisory", "content": "前回の環境に関する指摘"}
  ]
}
```

既存の 6 項目に `checks` と `priorFindings` を加えます。`issueNumber` は文字列、`workDir` は投入時の相対パスです。`checkId` と前回指摘の `id` は、それぞれの配列内で一意にします。対象ファイルがある指摘の `location` は Git のリポジトリ相対パスを使い、特定のファイルがない場合は `null` を使います。初回レビューと実装の `priorFindings` や、割当検証がない場合の `checks` は `[]` です。

ジョブは処理前に割当と作業ディレクトリ・HEAD を照合します。割当から `targetSha` を転記し、`reservationId` を `runId` に、`jobType` を表に従って `stage` に対応付けます。次は Claude の外包内の `structured_output` に入る v1 結果の例です。

```json
{
  "version": 1,
  "stage": "code-review",
  "targetSha": "0123456789abcdef0123456789abcdef01234567",
  "runId": "r-example-001",
  "technicalVerdict": "ESCALATE",
  "report": "F1 は比較対象の閲覧権限がなく再確認できないため判断を依頼する。F2 は別工程の挙動を誤認した指摘だったため解消とした。",
  "unperformedChecks": [
    {"checkId": "review", "content": "指定差分の確認", "reason": "比較対象の閲覧権限がない"},
    {"checkId": "ci", "content": "後続 CI の確認", "reason": "子 PR の CI が完了した後に呼出元が確認する"}
  ],
  "findings": [
    {"id": "F1", "location": "internal/runner/runner.go", "severity": "blocking", "origin": "continued", "content": "閲覧権限がなく再確認できていない"}
  ],
  "resolvedFindingIds": ["F2"],
  "changeSummary": "",
  "commitMessage": ""
}
```

- 未実施の割当検証は `checkId` と `content` をそのまま転記し、理由を付けて 1 回ずつ列挙します。呼出元は元の割当から担当を確認します。呼出元担当の後続検証だけが残る場合は `PASS` が可能です。ジョブ担当の未実施を含む `PASS` は受領できません。
- レビューでは blocking が残れば `PASS` を返せず、`REVISE` には blocking が必要です。新規指摘には新しい ID を使います。継続指摘は記述や箇所が変わっても前回と同じ ID を使います。前回の全 ID を継続と解消のいずれか一方に分類します。PR10 の申し送りどおり、確認できない指摘を伴う `ESCALATE` ではその ID を継続し、誤りと確認した前回指摘は解消 ID に含めて `report` に理由を書きます。受領例は分類の完全性を確認し、調査の根拠や理由は報告で確認します。
- 実装は `findings`・`resolvedFindingIds` を `[]` にします。変更がある場合は変更要約とコミットメッセージ案を記入します。変更がない場合は要約に理由を記してコミットメッセージ案は空文字列にします。レビューは両欄を空文字列にします。
- `report` は人が読む技術報告です。`ESCALATE` は人の判断を要する場合に使用し、理由を報告します。

## 呼出元での受領

1. 全入口で予約を 1 件に限定し、固定出力先 `SLOT/output/result.json` の親を予約ごとに空の実ディレクトリとして用意します。CLI 本体だけが生成でき、受領者だけが読み取れるようにし、コマンドと組込ツールからは親を含め読書き不可にします。割当・実 HEAD・投入の `workDir` とキーを独立に照合し、同じ投入の受付 `jobId` を記録します。受付が不明なら同じキーで再照会します。
2. `GET /jobs/{id}` で ID・具体 type・成功終端・終了コード 0 を確認します。照会に `workDir` は含まれないため、投入と受付の記録で照合します。成功終端は runner の直接子回収を含みます。取消記録も確認し、残留書き手と副作用を確認した上でディレクトリごと予約の保護領域へ固定・退避します。失敗、再起動、取消、タイムアウト、受付不明でも枠は閉鎖したまま確認します。次の投入には新しい予約と空枠を使い、同じ受付の読戻しには既受領記録を使います。
3. 呼出元は元の `Reservation`、受付を結び付けた `Submission`、照会の `JobStatus`、退避後の実ディレクトリと予約 ID を記録した `Snapshot` を [`Receive`](receive.go) に渡します。`PreparedEmpty` と `Sealed` は呼出元が実際に準備と固定を確認して設定します。実装時の `WorktreeChanged` も呼出元が差分を確認して設定します。受領例は固定した `result.json` だけを読み、空・1 MiB 超・リンク・不完全な JSON・外包や契約の違反を拒否します。失敗時は判定を返さず、診断を共有する場合は秘密を除去します。
4. 成功時は v1 結果に `jobId` と `registrationStatus=pending` を付けて返します。受領例が返す判定と、呼出元が登録を読戻して設定する `registered` は独立です。人向けの表示にも受領した `report`・`findings`・`unperformedChecks` を使います。

G01 はリポジトリルートで `go test -count=1 ./examples/jobs/result-v1` を実行します。Go の標準ライブラリを使い、合成入力で両 CLI の結果を検証します。
