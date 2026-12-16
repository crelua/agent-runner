import copy
import importlib.util
import json
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("validator", ROOT / "scripts/validate-plan.py")
validator = importlib.util.module_from_spec(spec)
spec.loader.exec_module(validator)
SCHEMA = json.loads((ROOT / "schemas/plan.schema.json").read_text())

def fixture():
    a = "REQ-0001-A01"
    scope = dict(change=["module"], impact=[], reference=[], preserve=[], outOfScope=[], notApplicableReason="new module")
    task = dict(id="T1", operation="create", purpose="implement", scope=scope, designIds=["D1"], acceptanceIds=[a], testGroupIds=["G1"], startAfter=[], mergeAfter=[], parallelConditions=[], integrationPrerequisites=[], dependencyArtifacts=[], deliverables=["module"], completionCriteria=["test passes"], handoff="module", expectedState="working", temporaryFailures=[], difficulty="low", difficultyReason="small")
    return dict(schemaVersion=1, requirementId="REQ-0001", revision="1", baseline="abc", requirementRef="#1", investigationRef="#2", investigationAcceptance=dict(result="PASS", evidence=["report"]), summary="module", acceptanceCriteria=[dict(id=a, description="works")], design=[dict(id="D1", responsibility="module", decision="create", rationale="requirement", contract="interface", constraints=[], sources=["#1"])], scope=scope, perspectives=[dict(id="P01", result="OK", evidence="report")], tasks=[task], testGroups=[dict(id="G1", target="module", purpose="verify", perspectives=["normal"], expectedResult="works", method="test", level="task", environment="test", data="fixture", dependencies=[], asset="persistent", designIds=["D1"], taskIds=["T1"], acceptanceIds=[a])], risks=[], openItems=[], approvalRequests=[], artifacts=[], replan=None)

class ValidationTests(unittest.TestCase):
    def test_valid(self):
        self.assertEqual(validator.validate(fixture(), SCHEMA), [])

    def test_invalid(self):
        cases = []
        p = fixture(); del p["baseline"]; cases.append(("required", p))
        p = fixture(); p["tasks"].append(copy.deepcopy(p["tasks"][0])); cases.append(("duplicate", p))
        p = fixture(); p["tasks"][0]["designIds"] = ["missing"]; cases.append(("reference", p))
        p = fixture(); p["tasks"][0]["startAfter"] = ["T1"]; cases.append(("cycle", p))
        p = fixture(); p["testGroups"][0]["acceptanceIds"] = []; cases.append(("coverage", p))
        p = fixture(); p["investigationAcceptance"]["evidence"] = []; cases.append(("evidence", p))
        p = fixture(); p["openItems"] = [dict(description="unknown", blocking=True, impact="blocked", resolution="investigate")]; cases.append(("blocking", p))
        for name, plan in cases:
            with self.subTest(name=name):
                self.assertTrue(validator.validate(plan, SCHEMA))

    def test_recovery_order(self):
        p = fixture()
        t = copy.deepcopy(p["tasks"][0]); t["id"] = "T2"
        p["tasks"].append(t); p["testGroups"][0]["taskIds"].append("T2")
        p["tasks"][0]["temporaryFailures"] = [dict(testGroupId="G1", reason="pending", expectedFailure="not ready", recoveryTaskId="T2", recoveryCondition="ready", restriction="no release")]
        self.assertTrue(any("not ordered" in e for e in validator.validate(p, SCHEMA)))
        t["mergeAfter"] = ["T1"]
        self.assertEqual(validator.validate(p, SCHEMA), [])

if __name__ == "__main__":
    unittest.main()
