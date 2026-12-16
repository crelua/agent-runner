#!/usr/bin/env python3
"""Validate a plan JSON without orchestration. Requires jsonschema 4.x."""
import hashlib
import json
import sys
from pathlib import Path

def validate(plan, schema):
    from jsonschema import Draft202012Validator
    errors = [f"{e.json_path}: {e.message}" for e in Draft202012Validator(schema).iter_errors(plan)]
    if errors:
        return errors
    def index(key):
        result = {}
        for item in plan[key]:
            if item["id"] in result:
                errors.append(f"{key}: duplicate ID {item['id']}")
            result[item["id"]] = item
        return result
    ac, design, tasks, tests, perspectives = map(index, ("acceptanceCriteria", "design", "tasks", "testGroups", "perspectives"))
    def refs(owner, values, target):
        for value in values:
            if value not in target:
                errors.append(f"{owner}: unknown reference {value}")
    for key in ac:
        import re
        if not re.fullmatch(re.escape(plan["requirementId"]) + r"-A[0-9]{2,}", key):
            errors.append(f"invalid acceptance ID {key}")
    for key, t in tasks.items():
        for field, target in (("designIds", design), ("acceptanceIds", ac), ("testGroupIds", tests), ("startAfter", tasks), ("mergeAfter", tasks)):
            refs(key + "." + field, t[field], target)
        for failure in t["temporaryFailures"]:
            refs(key, [failure["testGroupId"]], tests)
            refs(key, [failure["recoveryTaskId"]], tasks)
            if failure["recoveryTaskId"] == key:
                errors.append(f"{key}: recovery must be a subsequent task")
        for g in t["testGroupIds"]:
            if g in tests and key not in tests[g]["taskIds"]:
                errors.append(f"{key}/{g}: asymmetric task-test reference")
    for key, g in tests.items():
        for field, target in (("designIds", design), ("taskIds", tasks), ("acceptanceIds", ac)):
            refs(key + "." + field, g[field], target)
        for t in g["taskIds"]:
            if t in tasks and key not in tasks[t]["testGroupIds"]:
                errors.append(f"{key}/{t}: asymmetric test-task reference")
    for key in design:
        if not any(key in t["designIds"] for t in tasks.values()):
            errors.append(f"unassigned design {key}")
    for key in ac:
        if not any(key in t["acceptanceIds"] and any(g in tests and key in tests[g]["acceptanceIds"] for g in t["testGroupIds"]) for t in tasks.values()):
            errors.append(f"acceptance {key}: missing linked task and verification")
    # Start dependencies also constrain integration order.
    graph = {k: set(t["startAfter"] + t["mergeAfter"]) for k, t in tasks.items()}
    for key, task in tasks.items():
        for failure in task['temporaryFailures']:
            recovery = failure['recoveryTaskId']
            if recovery not in graph or recovery == key:
                continue
            pending = list(graph[recovery])
            visited = set()
            while pending:
                node = pending.pop()
                if node not in visited:
                    visited.add(node)
                    pending.extend(graph.get(node, ()))
            if key not in visited:
                errors.append(f'{key}: recovery task {recovery} is not ordered after the failing task')
    remaining = set(graph)
    while remaining:
        ready = {k for k in remaining if not (graph[k] & remaining)}
        if not ready:
            errors.append("dependency/merge cycle: " + ", ".join(sorted(remaining)))
            break
        remaining -= ready
    for item in plan["openItems"]:
        if item["blocking"]:
            errors.append("blocking open item: " + item["description"])
    return errors

def main():
    if len(sys.argv) != 2:
        print("usage: validate-plan.py PLAN.json", file=sys.stderr)
        return 2
    try:
        raw = Path(sys.argv[1]).read_bytes()
        def unique(pairs):
            result = {}
            for k, v in pairs:
                if k in result:
                    raise ValueError("duplicate JSON key: " + k)
                result[k] = v
            return result
        plan = json.loads(raw, object_pairs_hook=unique)
        schema = json.loads((Path(__file__).resolve().parent.parent / "schemas/plan.schema.json").read_text(encoding="utf-8"))
        errors = validate(plan, schema)
        print(json.dumps({"revision": plan.get("revision") if isinstance(plan, dict) else None, "sha256": hashlib.sha256(raw).hexdigest(), "result": "FAIL" if errors else "PASS", "errors": errors}, ensure_ascii=False))
        return 1 if errors else 0
    except (OSError, ValueError, ImportError) as exc:
        print(str(exc), file=sys.stderr)
        return 2

if __name__ == "__main__":
    sys.exit(main())
