"""Model download and checksum pinning, against a local HTTP server."""

from __future__ import annotations

import hashlib
import threading
from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest

from embedder import fetch as fetch_mod
from embedder.manifest import ChecksumError, ModelSpec, load_manifest, verify


def spec_for(files: dict[str, str]) -> ModelSpec:
    return ModelSpec(
        name="tiny",
        repo="org/tiny",
        revision="abc",
        license="MIT",
        dim=768,
        max_tokens=8,
        onnx="m.onnx",
        pooling="mean",
        dense=None,
        normalize=True,
        query_prefix="",
        doc_prefix="",
        files=files,
    )


@pytest.fixture
def hub(tmp_path: Path):
    root = tmp_path / "hub" / "org" / "tiny" / "resolve" / "abc"
    root.mkdir(parents=True)
    (root / "m.onnx").write_bytes(b"model-bytes")
    (root / "sub").mkdir()
    (root / "sub" / "t.json").write_bytes(b"{}")

    class Quiet(SimpleHTTPRequestHandler):
        def log_message(self, format: str, *args: object) -> None:  # noqa: A002
            pass

    httpd = ThreadingHTTPServer(("127.0.0.1", 0), partial(Quiet, directory=str(tmp_path / "hub")))
    threading.Thread(target=httpd.serve_forever, daemon=True).start()
    yield f"http://127.0.0.1:{httpd.server_address[1]}"
    httpd.shutdown()
    httpd.server_close()


def sha(b: bytes) -> str:
    return hashlib.sha256(b).hexdigest()


def test_fetch_writes_verified_files(hub: str, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
    monkeypatch.setattr(fetch_mod, "HF_BASE", hub)
    spec = spec_for({"m.onnx": sha(b"model-bytes"), "sub/t.json": sha(b"{}")})
    out = fetch_mod.fetch(spec, tmp_path / "models")
    assert (out / "m.onnx").read_bytes() == b"model-bytes"
    verify(spec, out)
    # Present and correct: nothing is downloaded again.
    monkeypatch.setattr(fetch_mod, "HF_BASE", "http://127.0.0.1:9")
    fetch_mod.fetch(spec, tmp_path / "models")


def test_a_wrong_hash_is_never_left_in_place(
    hub: str, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
):
    monkeypatch.setattr(fetch_mod, "HF_BASE", hub)
    spec = spec_for({"m.onnx": "0" * 64})
    with pytest.raises(ChecksumError):
        fetch_mod.fetch(spec, tmp_path / "models")
    assert not (tmp_path / "models" / "tiny" / "m.onnx").exists()
    assert not (tmp_path / "models" / "tiny" / "m.onnx.part").exists()


def test_verify_catches_a_swapped_file(tmp_path: Path):
    (tmp_path / "m.onnx").write_bytes(b"other")
    with pytest.raises(ChecksumError, match="pinned"):
        verify(spec_for({"m.onnx": sha(b"model-bytes")}), tmp_path)
    with pytest.raises(ChecksumError, match="missing"):
        verify(spec_for({"x.bin": sha(b"")}), tmp_path)


def test_the_manifest_pins_every_file_leaf_ir_loads():
    spec = load_manifest()["leaf-ir"]
    assert len(spec.revision) == 40
    for needed in (spec.onnx, spec.onnx + "_data", "tokenizer.json", spec.dense):
        assert needed in spec.files
    assert all(len(h) == 64 for h in spec.files.values())
    assert spec.license in ("Apache-2.0", "MIT")
