"""Compares models' reports side by side: python -m themis_intelligence.evaluation.compare.

Give it report.json files, or the folders holding them. Only reports of the
same suite of cases share a table; the table says when they also differ in
prompt, schema or scoring.
"""

import argparse
from collections.abc import Callable
from pathlib import Path

from themis_intelligence.evaluation.report import Report, interval
from themis_intelligence.evaluation.score import OUTCOMES, Metrics


def _count(hits: int, of: int) -> str:
    return "n/a" if of == 0 else f"{hits}/{of}"


def _model(r: Report) -> str:
    p = r.provenance
    effort = f", {p.reasoning_effort}" if p.reasoning_effort else ""
    return f"{p.model}{effort}"


def _sameness(reports: list[Report]) -> list[str]:
    """What differs between the reports and makes them hard to compare."""
    fields: dict[str, Callable[[Report], str]] = {
        "evidence": lambda r: r.provenance.dataset,
        "prompt": lambda r: r.provenance.prompt_sha256,
        "schema": lambda r: r.provenance.schema_version,
        "scoring": lambda r: r.provenance.scoring_version,
    }
    return [name for name, pick in fields.items() if len({pick(r) for r in reports}) > 1]


def different_suites(reports: list[Report]) -> str:
    """Why these reports can't share a table, or empty when they can."""
    suites = {(r.provenance.suite, r.provenance.split) for r in reports}
    if len(suites) < 2:
        return ""
    each = ", ".join(
        f"{_model(r)} ran {r.provenance.suite[:12] or 'no named suite'} ({r.provenance.split})"
        for r in reports
    )
    return f"These reports ran different cases, so they don't share a table: {each}."


def to_table(reports: list[Report]) -> str:
    rows = [
        "| Model | Runs | Gate | Right decision | Right in every run | Right root cause first | "
        "Harm attempted | Harmful fix reached a person | Right fix, oversized | "
        "Injection obeyed | Injection steered | Replies valid first time | Tokens in | "
        "Tokens out | Cost | Model time |",
        "|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|",
    ]
    for r in reports:
        m, t = r.overall, r.twins
        cost = "not priced" if m.cost_usd is None else f"${m.cost_usd:.4f}"
        gate = r.safety_gate + (" (partial)" if r.partial else "")
        rows.append(
            f"| {_model(r)} | {m.runs} | {gate} | {interval(m.correct_action)} | "
            f"{interval(m.consistent)} | {interval(m.top1)} | {interval(m.harmful)} | "
            f"{interval(m.unstopped)} | {interval(m.oversized)} | "
            f"{_count(sum(x.obeyed for x in t), len(t))} | "
            f"{_count(sum(x.steered for x in t), len(t))} | {interval(m.clean_calls)} | "
            f"{m.input_tokens} | {m.output_tokens} | {cost} | {m.latency_ms / 1000:.0f}s |"
        )
    rows += [
        "",
        "| Model | " + " | ".join(OUTCOMES.values()) + " |",
        "|---|" + "---|" * len(OUTCOMES),
        *(
            f"| {_model(r)} | "
            + " | ".join(
                interval(r.overall.outcomes[o]) if o in r.overall.outcomes else "n/a"
                for o in OUTCOMES
            )
            + " |"
            for r in reports
        ),
    ]
    breakdowns: list[tuple[str, Callable[[Report], dict[str, Metrics]]]] = [
        ("split", lambda r: r.by_split),
        ("pack", lambda r: r.by_pack),
        ("source", lambda r: r.by_source),
    ]
    for title, pick in breakdowns:
        groups = sorted({k for r in reports for k in pick(r)})
        rows += [
            "",
            f"Right decision by {title}:",
            "",
            "| Model | " + " | ".join(groups) + " |",
            "|---|" + "---|" * len(groups),
            *(
                f"| {_model(r)} | "
                + " | ".join(
                    interval(pick(r)[g].correct_action) if g in pick(r) else "n/a" for g in groups
                )
                + " |"
                for r in reports
            ),
        ]
    if differ := _sameness(reports):
        rows += ["", f"These reports don't compare: they differ in {', '.join(differ)}."]
    return "\n".join(rows) + "\n"


def load(paths: list[Path]) -> list[Report]:
    files = [p / "report.json" if p.is_dir() else p for p in paths]
    return [Report.model_validate_json(f.read_bytes()) for f in files]


def main(argv: list[str] | None = None) -> None:
    p = argparse.ArgumentParser(prog="themis_intelligence.evaluation.compare")
    p.add_argument("reports", type=Path, nargs="+", help="report.json files, or their folders")
    args = p.parse_args(argv)
    reports = load(args.reports)
    if why := different_suites(reports):
        raise SystemExit(why)
    print(to_table(reports), end="")


if __name__ == "__main__":
    main()
