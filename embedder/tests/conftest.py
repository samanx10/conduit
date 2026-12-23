"""Shared fixtures. The real model is loaded once per session.

Tests that need the model files skip when they are absent, unless
EMBEDDER_REQUIRE_MODELS=1 (CI's embedder job sets it after its cached download),
in which case a missing model is a failure, not a silent skip.
"""

from __future__ import annotations

import os
from pathlib import Path

import pytest

from embedder.fetch import DEFAULT_DIR
from embedder.manifest import load_manifest
from embedder.models import OnnxEncoder, load


@pytest.fixture(scope="session")
def leaf_ir() -> OnnxEncoder:
    spec = load_manifest()["leaf-ir"]
    root = Path(os.environ.get("EMBEDDER_MODEL_DIR", str(DEFAULT_DIR)))
    model_dir = root / spec.name
    if not (model_dir / spec.onnx).is_file():
        if os.environ.get("EMBEDDER_REQUIRE_MODELS") == "1":
            pytest.fail(f"model files missing in {model_dir}: run python -m embedder.fetch")
        pytest.skip(f"model files missing in {model_dir}: run python -m embedder.fetch")
    # A fixed thread count, so CI numbers are comparable run to run.
    return load(spec, model_dir, threads=2)
