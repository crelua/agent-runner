# Linux systemd 常駐例

`agent-runner.service` は、Linux 環境で `agent-runner serve` を `systemd` からフォアグラウンド起動・常駐させるためのユニットファイル例です。起動前のトークンファイル検査には、[examples/launchd/agent-runner-serve.sh](../launchd/agent-runner-serve.sh)（Linux の GNU `stat` にも対応済み）を共通ラッパーとして使用します。

> **注意**: このユニットファイル例は macOS 環境で作成されたものであり、Linux 実機（`systemd`）での起動・`SIGTERM` 停止・`journald` ログ出力は導入先または Linux 環境で確認してください。

## 配置と設定

1. `examples/launchd/agent-runner-serve.sh` を配置先（例: `/opt/agent-runner/libexec/agent-runner-serve.sh`）にコピーし、スクリプト内の `token_file` と `runner` の `/ABSOLUTE/PATH/agent-runner/...` を実パスに置換します。
2. `agent-runner.service` をコピーし、以下のマーカーを実パスに置換します（置換後、`grep -c '/ABSOLUTE/PATH' agent-runner.service` が `0` になることを確認してください）。
   - `AGENT_RUNNER_DATA_DIR`（例: `AR_HOME/data`）
   - `AGENT_RUNNER_CONFIG`（例: `/opt/agent-runner/etc/jobs.json`）
   - `ExecStart`（例: `/opt/agent-runner/libexec/agent-runner-serve.sh`）
3. `User` / `Group` を環境に合わせて設定します（`systemctl --user` で動かす場合は `User` / `Group` を削除し、`[Install]` の `WantedBy=default.target` に変更します）。
4. ユニットファイルを `/etc/systemd/system/agent-runner.service`（ユーザーサービスの場合は `~/.config/systemd/user/agent-runner.service`）へ配置し、構文を検証します。

```bash
systemd-analyze verify /etc/systemd/system/agent-runner.service
```

## 起動・確認・停止

```bash
# 有効化と起動
sudo systemctl daemon-reload
sudo systemctl enable --now agent-runner.service

# 状態とログの確認
sudo systemctl status agent-runner.service
sudo journalctl -u agent-runner.service -n 50 --no-pager

# 停止（SIGTERM による Graceful Shutdown）
sudo systemctl stop agent-runner.service
```

## 制約事項

- `agent-runner.service` 内に `AGENT_RUNNER_TOKEN` や外部 API キーなどの秘密情報を記載しないでください。
- 共通ラッパーが読み込む秘密は `AGENT_RUNNER_TOKEN` のみです。`ANTHROPIC_API_KEY` や `COPILOT_GITHUB_TOKEN` を環境変数で渡すジョブ定義を使う場合の制約は [docs/usage.md §9](../../docs/usage.md#9-macos-launchd-で常駐させる) と同じです。
