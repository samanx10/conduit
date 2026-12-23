"""The model manifest (models.json): which files make up a model, pinned by sha256.

Standard library only, so the image's download stage needs nothing installed.
"""

from __future__ import annotations

import hashlib
import json
from dataclasses import dataclass
from pathlib import Path

MANIFEST = Path(__file__).resolve().parent.parent / "models.json"


@dataclass(frozen=True)
class ModelSpec:
    name: str
    repo: str
    revision: str
    license: str
    dim: int
    max_tokens: int
    onnx: str
    pooling: str
    dense: str | None
    normalize: bool
    query_prefix: str
    doc_prefix: str
    files: dict[str, str]

    @property
    def id(self) -> str:
        """The pinned identity, as stored in embedding_spaces.model."""
        return f"{self.repo}@{self.revision}"


def load_manifest(path: Path = MANIFEST) -> dict[str, ModelSpec]:
    raw = json.loads(path.read_text(encoding="utf-8"))
    out: dict[str, ModelSpec] = {}
    for name, m in raw["models"].items():
        if m["pooling"] not in ("mean", "cls"):
            raise ValueError(f"{name}: unsupported pooling {m['pooling']!r}")
        out[name] = ModelSpec(
            name=name,
            repo=m["repo"],
            revision=m["revision"],
            license=m["license"],
            dim=int(m["dim"]),
            max_tokens=int(m["max_tokens"]),
            onnx=m["onnx"],
            pooling=m["pooling"],
            dense=m.get("dense"),
            normalize=bool(m.get("normalize", True)),
            query_prefix=m.get("query_prefix", ""),
            doc_prefix=m.get("doc_prefix", ""),
            files=dict(m["files"]),
        )
    return out


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for block in iter(lambda: f.read(1 << 20), b""):
            h.update(block)
    return h.hexdigest()


class ChecksumError(Exception):
    """A model file is missing or is not the pinned one."""


def verify(spec: ModelSpec, model_dir: Path) -> None:
    """Raise ChecksumError unless every pinned file is present with its hash."""
    for rel, want in spec.files.items():
        path = model_dir / rel
        if not path.is_file():
            raise ChecksumError(f"{spec.name}: {rel} is missing from {model_dir}")
        got = sha256_file(path)
        if got != want:
            raise ChecksumError(f"{spec.name}: {rel} has sha256 {got}, pinned {want}")
