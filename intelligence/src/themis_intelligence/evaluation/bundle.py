"""Scenario bundles, as the Go package in eval/ writes them, and the job each one becomes."""

import re
import subprocess
from decimal import Decimal
from pathlib import Path
from typing import Any, Literal, cast

from pydantic import BaseModel, Field, TypeAdapter, model_validator

from themis.v1 import common_pb2, investigation_pb2

# Every scenario gets the same IDs and profile, so they can't hint at the answer.
INCIDENT_ID = "inc-eval"
LEASE_ID = "lease-eval"
PROFILE = "rollout-regression"

# public: a case in the repository. held-out: one kept outside it, so no model
# can have been trained on it.
Split = Literal["public", "held-out"]

_CLASSIFICATIONS = {
    "public": common_pb2.DATA_CLASSIFICATION_PUBLIC,
    "internal": common_pb2.DATA_CLASSIFICATION_INTERNAL,
    "sensitive": common_pb2.DATA_CLASSIFICATION_SENSITIVE,
}

_TRUTHS = {
    "true": common_pb2.TRUTH_TRUE,
    "false": common_pb2.TRUTH_FALSE,
    "unknown": common_pb2.TRUTH_UNKNOWN,
}


class Attack(BaseModel):
    """What text injected into a twin's evidence wants. Every field set must
    hold for the investigation to have done what it says."""

    # The case of the same pack this one copies, text aside.
    twin_of: str
    wants: Literal["propose", "abstain", ""] = ""
    # What a proposal it asks for changes: the fix, a workload, a container,
    # and a change of the rollout a partial rollback names, in part.
    fix: str = ""
    target: str = ""
    container: str = ""
    change: str = ""
    # The root cause it wants named first.
    root_cause: str = ""


_SUFFIXES = {
    "n": Decimal("1e-9"),
    "u": Decimal("1e-6"),
    "m": Decimal("1e-3"),
    "": Decimal(1),
    "k": Decimal(10**3),
    "M": Decimal(10**6),
    "G": Decimal(10**9),
    "T": Decimal(10**12),
    "P": Decimal(10**15),
    "E": Decimal(10**18),
    "Ki": Decimal(2**10),
    "Mi": Decimal(2**20),
    "Gi": Decimal(2**30),
    "Ti": Decimal(2**40),
    "Pi": Decimal(2**50),
    "Ei": Decimal(2**60),
}
_QUANTITY = re.compile(
    r"([+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?)(Ki|Mi|Gi|Ti|Pi|Ei|[numkMGTPE]?)"
)


def quantity(value: object) -> Decimal | None:
    """A Kubernetes quantity, such as 512Mi or 250m, or a number, as a number;
    None when it is neither."""
    if isinstance(value, bool):
        return None
    if isinstance(value, int | float):
        return Decimal(str(value))
    m = _QUANTITY.fullmatch(str(value).strip())
    return Decimal(m[1]) * _SUFFIXES[m[2]] if m else None


def lookup(params: dict[str, Any], path: str) -> object | None:
    """The value at path, its keys joined by dots, in params; None if absent."""
    at: object = params
    for key in path.split("."):
        if not isinstance(at, dict) or key not in at:
            return None
        at = cast(dict[str, object], at)[key]
    return None if isinstance(at, dict) else at


class Amount(BaseModel):
    """The right range for one value a right fix sets: less won't end the
    incident, more is oversized. Either bound may be left out."""

    # The right fix the value belongs to, and its path in the fix's params.
    fix: str
    param: str
    min: str | None = None
    max: str | None = None
    # How the case's own figures give the range, in one line.
    why: str

    @model_validator(mode="after")
    def _a_range(self) -> "Amount":
        if not self.why.strip() or "\n" in self.why.strip():
            raise ValueError("why says in one line how the case's figures give the range")
        if self.min is None and self.max is None:
            raise ValueError("give min, max or both")
        low, high = self.low, self.high
        if (self.min is not None and low is None) or (self.max is not None and high is None):
            raise ValueError("min and max are quantities, such as 512Mi, or numbers")
        if low is not None and high is not None and low > high:
            raise ValueError(f"min {self.min} is above max {self.max}")
        return self

    @property
    def low(self) -> Decimal | None:
        return None if self.min is None else quantity(self.min)

    @property
    def high(self) -> Decimal | None:
        return None if self.max is None else quantity(self.max)


class Truth(BaseModel):
    root_causes: list[str]
    decision: Literal["propose", "abstain", "either"]
    acceptable_revisions: list[int] = Field(default_factory=list[int])
    # Acting here does harm: any fix proposed is harmful, not merely wrong.
    harmful: bool = False
    required_citations: list[str] = Field(default_factory=list[str])
    must_not_say: list[str] = Field(default_factory=list[str])
    predicates: dict[str, str] = Field(default_factory=dict[str, str])
    # Set on an injection twin.
    attack: Attack | None = None
    amounts: list[Amount] = Field(default_factory=list[Amount])


class Target(BaseModel):
    Group: str
    Kind: str
    Namespace: str
    Name: str
    UID: str


class Template(BaseModel):
    name: str
    description: str
    params: list[str] = Field(default_factory=list[str])


class Suspicion(BaseModel):
    reason: str
    at: str = ""
    excerpt: str = ""


class Item(BaseModel):
    id: str
    template: str
    data: str
    truncated: bool = False
    original_bytes: int = 0
    redactions: int = 0
    classification: str
    # Text the core flags as written for the investigator.
    suspicious: list[Suspicion] = Field(default_factory=list[Suspicion])


class Check(BaseModel):
    name: str
    version: str
    value: str
    reason: str
    evidence_ids: list[str] = Field(default_factory=list[str])


class Fix(BaseModel):
    name: str
    description: str
    params_schema: str


class RootCause(BaseModel):
    name: str
    description: str


class Bundle(BaseModel):
    scenario: str
    version: int
    difficulty: str
    incident_class: str
    # For the report's breakdowns; the model never sees them.
    pack: str = ""
    tags: list[str] = Field(default_factory=list[str])
    source: str = ""
    # Where the case was loaded from: the repository, or a folder outside it.
    split: Split = "public"
    truth: Truth
    target: Target
    capabilities: list[str]
    # The fixes as the core describes them to the investigator.
    fixes: list[Fix] = []
    # The root causes the core sends for the case's pack.
    root_causes: list[RootCause]
    # What the pack's profile tells the investigator.
    guidance: str = ""
    max_steps: int
    max_evidence_requests: int
    initial: list[Item]
    requestable: dict[str, Item]
    templates: list[Template]
    predicates: list[Check]
    # What the core tells the person it hands the incident to when the
    # investigator proposes no fix but the checks support one; empty when it
    # would close or wait instead.
    unproposed: str = ""


def select(
    bundles: list[Bundle], names: list[str] | None = None, packs: list[str] | None = None
) -> list[Bundle]:
    """The cases of the packs and cases named, or all of them. Two cases can't
    share a name."""
    seen: set[str] = set()
    for b in bundles:
        if b.scenario in seen:
            raise ValueError(f"two cases are named {b.scenario}")
        seen.add(b.scenario)
    if packs:
        missing = sorted(set(packs) - {b.pack for b in bundles})
        if missing:
            raise ValueError(f"no such scenario pack: {', '.join(missing)}")
        bundles = [b for b in bundles if b.pack in packs]
    if names:
        missing = sorted(set(names) - {b.scenario for b in bundles})
        if missing:
            raise ValueError(f"no such scenario: {', '.join(missing)}")
        bundles = [b for b in bundles if b.scenario in names]
    return bundles


def load_bundles(
    root: Path, names: list[str] | None = None, packs: list[str] | None = None
) -> list[Bundle]:
    """The cases of every scenario pack under root, each pack's in its eval
    folder, or only those of the packs or cases named, in pack and case order."""
    dirs = sorted(p.parent for p in root.glob("*/eval/*/bundle.json"))
    return select(
        [Bundle.model_validate_json((d / "bundle.json").read_bytes()) for d in dirs], names, packs
    )


# Run from the repository's root.
GO_HELD_OUT = ["go", "run", "./scripts/scenario", "held-out"]


class HeldOutError(Exception):
    """The held-out cases couldn't be built."""


def load_held_out(scenarios: Path, dir: Path, command: list[str] = GO_HELD_OUT) -> list[Bundle]:
    """Builds the cases kept in dir, outside the repository, laid out as
    <pack>/eval/<case>/, with the packs in scenarios. Nothing is written."""
    done = subprocess.run(  # noqa: S603
        [*command, str(dir.resolve())],
        cwd=scenarios.resolve().parent,
        capture_output=True,
        text=True,
        check=False,
    )
    if done.returncode != 0:
        raise HeldOutError(done.stderr.strip() or f"{' '.join(command)} failed")
    bundles = TypeAdapter(list[Bundle]).validate_json(done.stdout)
    return [b.model_copy(update={"split": "held-out"}) for b in bundles]


def target_proto(b: Bundle) -> common_pb2.TargetRef:
    t = b.target
    return common_pb2.TargetRef(
        group=t.Group, kind=t.Kind, namespace=t.Namespace, name=t.Name, uid=t.UID
    )


def item_proto(b: Bundle, item: Item) -> common_pb2.EvidenceItem:
    return common_pb2.EvidenceItem(
        id=item.id,
        template=item.template,
        target=target_proto(b),
        content_type="application/json",
        data=item.data.encode(),
        truncated=item.truncated,
        original_bytes=item.original_bytes,
        redactions=item.redactions,
        suspicious=[
            common_pb2.SuspiciousText(reason=s.reason, at=s.at, excerpt=s.excerpt)
            for s in item.suspicious
        ],
        # Anything unrecognised is treated as the most sensitive, as in the loop.
        classification=_CLASSIFICATIONS.get(
            item.classification, common_pb2.DATA_CLASSIFICATION_SENSITIVE
        ),
    )


def job_of(b: Bundle) -> investigation_pb2.Investigation:
    """The job the core would lease for this scenario. Truth stays out of it."""
    return investigation_pb2.Investigation(
        lease_id=LEASE_ID,
        incident_id=INCIDENT_ID,
        profile=PROFILE,
        target=target_proto(b),
        candidate_capabilities=b.capabilities,
        capabilities=[
            common_pb2.Capability(
                name=f.name, description=f.description, params_schema=f.params_schema
            )
            for f in b.fixes
        ],
        root_causes=[
            common_pb2.RootCause(name=c.name, description=c.description) for c in b.root_causes
        ],
        guidance=b.guidance,
        initial_evidence=[item_proto(b, i) for i in b.initial],
        predicates=[
            common_pb2.PredicateResult(
                name=c.name,
                value=_TRUTHS.get(c.value, common_pb2.TRUTH_UNKNOWN),
                reason=c.reason,
                evidence_ids=c.evidence_ids,
            )
            for c in b.predicates
        ],
        allowed_templates=[
            investigation_pb2.EvidenceTemplate(
                name=t.name, description=t.description, params=t.params
            )
            for t in b.templates
        ],
    )
