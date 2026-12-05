from pathlib import Path

import pytest

from tests.evaluation.helpers import oom
from tests.evaluation.test_report import held_out, provenance
from tests.evaluation.test_score import record
from themis_intelligence.evaluation.compare import main
from themis_intelligence.evaluation.report import build_report


def test_models_side_by_side(tmp_path: Path, capsys: pytest.CaptureFixture[str]) -> None:
    for name, p, bundles, runs in (
        ("qwen", provenance(model="qwen3:8b"), [oom()], [record(revision=9)]),
        (
            "claude",
            provenance(model="claude-sonnet-5-5", reasoning_effort="medium"),
            [oom()],
            [record()],
        ),
        (
            "newer",
            provenance(model="claude-haiku-5-5", prompt_sha256="0" * 64),
            [oom()],
            [record()],
        ),
        ("more", provenance(model="claude-haiku-5-5"), [oom(), held_out()], [record()]),
    ):
        (tmp_path / name).mkdir()
        report = build_report(p, bundles, runs, "")
        (tmp_path / name / "report.json").write_text(report.model_dump_json())

    main([str(tmp_path / "qwen"), str(tmp_path / "claude" / "report.json")])
    out = capsys.readouterr().out.splitlines()
    qwen, claude = out[2:4]
    assert qwen.startswith("| qwen3:8b | 1 | fail | 0/1 (0% to 79%) |")
    assert claude.startswith("| claude-sonnet-5-5, medium | 1 | pass | 1/1 (21% to 100%) |")
    # Where each run landed, model by model.
    assert any(line.startswith("| qwen3:8b | 0/1") and "1/1" in line for line in out[6:])

    main([str(tmp_path / "claude"), str(tmp_path / "newer")])
    assert "they differ in prompt" in capsys.readouterr().out

    # Reports of different suites never share a table.
    with pytest.raises(SystemExit, match="ran different cases"):
        main([str(tmp_path / "claude"), str(tmp_path / "more")])
