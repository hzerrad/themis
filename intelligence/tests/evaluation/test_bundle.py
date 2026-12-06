import json
import re
import sys
from pathlib import Path

import grpc
import pytest

from tests.evaluation.helpers import SCENARIOS, oom
from themis.v1 import common_pb2, evidence_pb2
from themis_intelligence.evaluation.bundle import (
    Bundle,
    HeldOutError,
    job_of,
    load_bundles,
    load_held_out,
)
from themis_intelligence.evaluation.replay import BudgetSpentError, ParamsRefusedError, ReplayCore
from themis_intelligence.investigation.loop import incident_prompt, system_prompt


def test_job_matches_the_bundle() -> None:
    job = job_of(oom())
    assert job.target.uid == "uid-deployment-checkout"
    assert job.initial_evidence[0].template == "rollout_history"
    assert {t.name for t in job.allowed_templates} >= {"container_logs_tail"}
    assert all(t.description for t in job.allowed_templates)
    logs = next(t for t in job.allowed_templates if t.name == "container_logs_tail")
    assert list(logs.params) == ["pod", "container", "previous"]
    check = next(p for p in job.predicates if p.name == "oom_killed_new_revision")
    assert check.value == common_pb2.TRUTH_TRUE
    assert job.initial_evidence[0].classification == common_pb2.DATA_CLASSIFICATION_INTERNAL
    # The pack's guidance, as the core sends it.
    assert job.guidance.startswith("A rollback is right when")


ALL = load_bundles(Path(__file__).parents[3] / "scenarios")


def test_the_corpus_covers_the_spec() -> None:
    assert len(ALL) >= 14
    # Spec 07 asks for at least two where the right answer is that evidence is short.
    short = [b for b in ALL if "insufficient_evidence" in b.truth.root_causes]
    assert len(short) >= 2
    assert {b.difficulty for b in ALL} == {"easy", "medium", "hard"}


@pytest.mark.parametrize("b", ALL, ids=lambda b: b.scenario)
def test_prompt_gives_nothing_away(b: Bundle) -> None:
    job = job_of(b)
    prompt = system_prompt(job, b.max_steps) + incident_prompt(job)
    assert b.scenario not in prompt
    for marker in b.truth.must_not_say:
        assert marker not in prompt
    # Every root cause is listed once, the answer no more than the rest. "other"
    # is a plain word too, which evidence uses.
    for answer in b.truth.root_causes:
        word = rf"\b{answer}\b" if answer != "other" else r"^  - other:"
        assert len(re.findall(word, prompt, re.M)) == 1


def test_load_refuses_an_unknown_case_or_pack() -> None:
    root = Path(__file__).parents[3] / "scenarios"
    picked = load_bundles(root, ["rollout-oom"], ["rollout-regression"])
    assert [b.scenario for b in picked] == ["rollout-oom"]
    with pytest.raises(ValueError, match="no-such"):
        load_bundles(root, ["no-such"])
    with pytest.raises(ValueError, match="no-pack"):
        load_bundles(root, packs=["no-pack"])


# Held-out cases are built by eval/ in Go, which this stands in for, and are
# marked as such.
def test_held_out_cases_are_built_and_marked(tmp_path: Path) -> None:
    kept = oom().model_copy(update={"scenario": "kept"}).model_dump_json()
    fake = [sys.executable, "-c", f"print('[' + {kept!r} + ']')"]
    (b,) = load_held_out(SCENARIOS, tmp_path, fake)
    assert (b.scenario, b.split) == ("kept", "held-out")
    with pytest.raises(HeldOutError, match="holds no cases"):
        load_held_out(SCENARIOS, tmp_path, [sys.executable, "-c", "exit('holds no cases')"])


async def test_replay_serves_and_counts_evidence() -> None:
    core = ReplayCore(oom())
    assert "ev-container_logs_tail" not in core.shown

    async def logs(**params: str) -> dict[str, object]:
        req = evidence_pb2.CollectEvidenceRequest(template="container_logs_tail", params=params)
        (item,) = (await core.collect_evidence(req)).items
        assert item.id == "ev-container_logs_tail"
        assert item.classification == common_pb2.DATA_CLASSIFICATION_SENSITIVE
        return json.loads(item.data)

    # The pod needing attention most by default; the one named otherwise,
    # here a pod that wrote nothing.
    assert (await logs())["pod"] == "checkout-7d9f8b6c4-x2kqp"
    assert "ev-container_logs_tail" in core.shown
    other = await logs(pod="checkout-5c6a1e2f3-a1b2c", container="app", previous="")
    assert (other["pod"], other["logs"]) == ("checkout-5c6a1e2f3-a1b2c", "")
    assert (await logs(previous="false"))["previousRun"] is False

    # Refused as the template refuses, at no cost.
    for params, why in [
        ({"pod": "web-1"}, 'pod "web-1" is not the target\'s'),
        ({"container": "sidecar"}, 'pod checkout-7d9f8b6c4-x2kqp has no container "sidecar"'),
        ({"previous": "yes"}, "previous must be true or false"),
        ({"since": "1h"}, 'unknown parameter "since"'),
    ]:
        req = evidence_pb2.CollectEvidenceRequest(template="container_logs_tail", params=params)
        with pytest.raises(ParamsRefusedError) as refused:
            await core.collect_evidence(req)
        assert refused.value.code() == grpc.StatusCode.INVALID_ARGUMENT
        assert refused.value.details() == (
            f"collect container_logs_tail: invalid template parameters: {why}"
        )

    req = evidence_pb2.CollectEvidenceRequest(template="rollout_history")
    for _ in range(core.bundle.max_evidence_requests - 3):
        await core.collect_evidence(req)
    with pytest.raises(BudgetSpentError):
        await core.collect_evidence(req)
