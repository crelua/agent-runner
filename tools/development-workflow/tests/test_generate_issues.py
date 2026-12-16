import importlib.util
import unittest
from pathlib import Path
from test_validate_plan import fixture

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("generator", ROOT / "scripts/generate-issues.py")
generator = importlib.util.module_from_spec(spec)
spec.loader.exec_module(generator)

class GenerationTests(unittest.TestCase):
    def test_deterministic(self):
        p = fixture()
        args = (p, "digest", "#4", "integration/REQ-0001", "#review")
        a = generator.render(*args)
        self.assertEqual(a, generator.render(*args))
        self.assertEqual(len(a), 1)
        self.assertEqual(a[0]["key"], "REQ-0001-T1")
        self.assertEqual(a[0]["labels"], ["implementation", "difficulty:low"])
        for value in ("interface", "REQ-0001-A01", "G1", "#review", "digest", "task-key: REQ-0001-T1"):
            self.assertIn(value, a[0]["body"])

    def test_dependency_and_acceptance(self):
        import copy
        p = fixture()
        t = copy.deepcopy(p["tasks"][0])
        t["id"] = "T2"
        t["startAfter"] = ["T1"]
        t["mergeAfter"] = ["T1"]
        p["tasks"].append(t)
        p["testGroups"][0]["taskIds"].append("T2")
        p["testGroups"][0]["level"] = "acceptance"
        a = generator.render(p, "digest", "#4", "branch", "#review")
        self.assertEqual(a[1]["startAfter"], ["T1"])
        self.assertEqual(a[1]["mergeAfter"], ["T1"])
        self.assertIn("T2", a[0]["body"])
        self.assertIn("最終受入", a[1]["body"])
        self.assertIn("### 実装・検証対象\n該当なし", a[1]["body"])
        self.assertIn("本タスクの実装成果物・コードレビュー対象に含めない", a[1]["body"])

    def test_separates_task_and_handoff_test_groups(self):
        import copy
        p = fixture()
        # G1 は level=task, asset=persistent（実装・検証対象）
        # G2 は level=acceptance, asset=persistent（level 単独で引き継ぎ対象）
        acc = copy.deepcopy(p["testGroups"][0])
        acc["id"] = "G2"
        acc["level"] = "acceptance"
        acc["asset"] = "persistent"
        # G3 は level=integration, asset=one-time（asset 単独で引き継ぎ対象）
        one_time = copy.deepcopy(p["testGroups"][0])
        one_time["id"] = "G3"
        one_time["level"] = "integration"
        one_time["asset"] = "one-time"
        # G4 は level=acceptance, asset=one-time（両方該当で引き継ぎ対象）
        both = copy.deepcopy(p["testGroups"][0])
        both["id"] = "G4"
        both["level"] = "acceptance"
        both["asset"] = "one-time"
        p["testGroups"].extend([acc, one_time, both])
        p["tasks"][0]["testGroupIds"].extend(["G2", "G3", "G4"])

        a = generator.render(p, "digest", "#4", "branch", "#review")
        body = a[0]["body"]
        impl_pos = body.index("### 実装・検証対象")
        handoff_pos = body.index("### 参考（最終受入・結合工程への引き継ぎ対象）")
        g1_pos = body.index("**id**: G1")
        g2_pos = body.index("**id**: G2")
        g3_pos = body.index("**id**: G3")
        g4_pos = body.index("**id**: G4")

        self.assertLess(impl_pos, g1_pos)
        self.assertLess(g1_pos, handoff_pos)
        self.assertLess(handoff_pos, g2_pos)
        self.assertLess(handoff_pos, g3_pos)
        self.assertLess(handoff_pos, g4_pos)
