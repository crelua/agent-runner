#!/usr/bin/env python3
"""Render validated plan tasks as JSON issue payloads; never writes to GitHub."""
import argparse
import hashlib
import json
import subprocess
import sys
from pathlib import Path

def bullets(values):
    return "\n".join("- " + str(v) for v in values) or "該当なし"

def fields(obj):
    return "\n".join("**" + k + "**: " + (bullets(v) if isinstance(v, list) else str(v)) for k, v in obj.items())

def render(plan, digest, plan_ref, branch, review_ref):
    indexes = {k: {v["id"]: v for v in plan[k]} for k in ("design", "acceptanceCriteria", "testGroups")}
    result = []
    for t in plan["tasks"]:
        key = plan["requirementId"] + "-" + t["id"]
        def section(n, title, body):
            return f"## {n}. {title}\n{body}\n"
        def selected(kind, ids):
            return "\n\n".join(fields(indexes[kind][i]) for i in ids)
        def is_handoff_test(group_id):
            group = indexes["testGroups"][group_id]
            return group["level"] == "acceptance" or group["asset"] == "one-time"
        task_test_ids = [i for i in t["testGroupIds"] if not is_handoff_test(i)]
        handoff_test_ids = [i for i in t["testGroupIds"] if is_handoff_test(i)]
        test_section = (
            "### 実装・検証対象\n"
            + (selected("testGroups", task_test_ids) or "該当なし")
            + "\n\n### 参考（最終受入・結合工程への引き継ぎ対象）\n"
            + "acceptance レベルまたは one-time 資産の詳細手順作成・実行は結合テスト工程の責務とし、本タスクの実装成果物・コードレビュー対象に含めない（必要な観測点・識別条件の引き継ぎのみ）。\n\n"
            + (selected("testGroups", handoff_test_ids) or "該当なし")
            + "\n\n### 一時失敗\n"
            + ("\n".join(fields(x) for x in t["temporaryFailures"]) or "該当なし")
        )
        body = [
            f"<!-- task-key: {key} -->",
            section(1, "タスク情報", bullets([plan["requirementRef"], t["id"], plan_ref, plan["revision"], digest, branch, plan["baseline"]])),
            section(2, "目的", t["purpose"]),
            section(3, "実装範囲", fields(t["scope"])),
            section(4, "設計・実装仕様", selected("design", t["designIds"]) + "\n\n### 受入条件\n" + selected("acceptanceCriteria", t["acceptanceIds"])),
            section(5, "変更対象", bullets(t["scope"]["change"]) + "\n### 影響範囲・参照対象\n" + bullets(t["scope"]["impact"] + t["scope"]["reference"])),
            section(6, "依存関係", fields({k: t[k] for k in ("startAfter", "mergeAfter", "parallelConditions", "integrationPrerequisites", "dependencyArtifacts")}) + "\n**後続タスク（着手依存）**: " + bullets([x["id"] for x in plan["tasks"] if t["id"] in x["startAfter"]]) + "\n**後続タスク（マージ依存）**: " + bullets([x["id"] for x in plan["tasks"] if t["id"] in x["mergeAfter"]])),
            section(7, "テスト・検証仕様", test_section),
            section(8, "完了条件", "\n".join("- [ ] " + x for x in t["completionCriteria"]) + "\n期待状態: " + t["expectedState"]),
            section(9, "成果物", bullets(t["deliverables"])),
            section(10, "引き継ぎ事項", t["handoff"] + "\n### 難易度の根拠\n" + t["difficultyReason"] + "\n### 計画レビュー（Advisory含む）\n" + review_ref + "\n### 共通リスク\n" + bullets(plan["risks"]) + "\n### 未確認事項\n" + ("\n".join(fields(x) for x in plan["openItems"]) or "該当なし")),
            section(11, "実装報告（正本）", "<!-- 実行ID、判定、検証結果・対象コミット・証跡、指摘対応を記録。 -->"),
            section(12, "関連資料", bullets([plan["requirementRef"], plan["investigationRef"], plan_ref, review_ref] + plan["artifacts"]))
        ]
        result.append({"key": key, "title": f"[{key}] {t['operation']}", "labels": ["implementation", "difficulty:" + t["difficulty"]], "body": "\n".join(body), "startAfter": t["startAfter"], "mergeAfter": t["mergeAfter"]})
    return result

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("plan", type=Path)
    parser.add_argument("--plan-ref", required=True)
    parser.add_argument("--baseline-branch", required=True)
    parser.add_argument("--review-ref", required=True)
    parser.add_argument("--expected-sha256", required=True)
    args = parser.parse_args()
    try:
        raw = args.plan.read_bytes()
        digest = hashlib.sha256(raw).hexdigest()
        if digest != args.expected_sha256:
            raise ValueError("plan SHA-256 mismatch")
        # Validate exactly the bytes rendered, not a second read of the input.
        import tempfile
        with tempfile.TemporaryDirectory() as directory:
            snapshot = Path(directory) / "plan.json"
            snapshot.write_bytes(raw)
            check = subprocess.run([sys.executable, str(Path(__file__).with_name("validate-plan.py")), str(snapshot)], capture_output=True, text=True)
        if check.returncode:
            print(check.stdout + check.stderr, file=sys.stderr)
            return check.returncode
        plan = json.loads(raw)
        print(json.dumps(render(plan, digest, args.plan_ref, args.baseline_branch, args.review_ref), ensure_ascii=False, indent=2))
        return 0
    except (OSError, ValueError) as exc:
        print(str(exc), file=sys.stderr)
        return 2

if __name__ == "__main__":
    sys.exit(main())
