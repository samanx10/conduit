"""Run a sentence-embedding model with ONNX Runtime: tokenize, encode, pool, project, normalise.

The pipeline is written out here instead of trusting whatever an ONNX export
happens to include. For MongoDB/mdbr-leaf-ir it is the sentence-transformers
stack in modules.json: BERT (MiniLM-L6) -> mean pooling over the attention
mask -> 2_Dense (384 -> 768, identity activation) -> L2 normalise. The spike
(ADR-009) measured cosine 1.000000 against sentence-transformers itself for
the fp32 export; the golden fixture (contracts/embedding-leaf-ir.json, made by
tools/make_golden.py with sentence-transformers) keeps it that way.

Prefixes are the caller's job (the gateway and the worker read them from the
embedding_spaces row), so this server works the same as any other
OpenAI-compatible endpoint and a query is never prefixed twice.
"""

from __future__ import annotations

import json
import os
import struct
from dataclasses import dataclass
from pathlib import Path
from typing import Protocol

import numpy as np
import onnxruntime as ort
from tokenizers import Tokenizer

from embedder.manifest import ModelSpec, verify

# Inputs are sorted by length and run in groups of this many, so one long
# passage doesn't pad a whole request of short ones to 512 tokens. 8 was the
# fastest and smallest measured (embedder.bench, 256 x ~217-token passages,
# 2 threads): 120 chunks/s at 247 MB peak RSS, against 111/s at 671 MB for 32.
GROUP = 8


class Encoder(Protocol):
    """What the HTTP server needs from a model. Tests substitute a fake."""

    @property
    def name(self) -> str: ...

    @property
    def dim(self) -> int: ...

    @property
    def model_id(self) -> str: ...

    def embed(self, texts: list[str]) -> tuple[np.ndarray, int]:
        """Unit vectors (len(texts) x dim, float32) and the token count."""
        ...


def load_safetensors(path: Path) -> dict[str, np.ndarray]:
    """Read a safetensors file (an 8-byte header length, a JSON header, raw tensors)."""
    raw = path.read_bytes()
    (n,) = struct.unpack("<Q", raw[:8])
    header = json.loads(raw[8 : 8 + n])
    base = 8 + n
    dtypes = {"F32": np.float32, "F16": np.float16, "BF16": None}
    out: dict[str, np.ndarray] = {}
    for key, meta in header.items():
        if key == "__metadata__":
            continue
        dtype = dtypes.get(meta["dtype"])
        if dtype is None:
            raise ValueError(f"{path}: tensor {key} has unsupported dtype {meta['dtype']}")
        start, end = meta["data_offsets"]
        out[key] = (
            np.frombuffer(raw[base + start : base + end], dtype=dtype)
            .reshape(meta["shape"])
            .astype(np.float32)
        )
    return out


def default_threads() -> int:
    return max(1, min(4, os.cpu_count() or 1))


@dataclass
class OnnxEncoder:
    spec: ModelSpec
    session: ort.InferenceSession
    tokenizer: Tokenizer
    weight: np.ndarray | None  # (out, in) of the Dense layer, or None
    bias: np.ndarray | None
    input_names: frozenset[str]

    @property
    def name(self) -> str:
        return self.spec.name

    @property
    def dim(self) -> int:
        return self.spec.dim

    @property
    def model_id(self) -> str:
        return self.spec.id

    def embed(self, texts: list[str]) -> tuple[np.ndarray, int]:
        if not texts:
            return np.zeros((0, self.dim), dtype=np.float32), 0
        out = np.zeros((len(texts), self.dim), dtype=np.float32)
        order = sorted(range(len(texts)), key=lambda i: len(texts[i]))
        tokens = 0
        for start in range(0, len(order), GROUP):
            idx = order[start : start + GROUP]
            vecs, n = self._embed_group([texts[i] for i in idx])
            out[idx] = vecs
            tokens += n
        return out, tokens

    def _embed_group(self, texts: list[str]) -> tuple[np.ndarray, int]:
        enc = self.tokenizer.encode_batch(texts)
        ids = np.array([e.ids for e in enc], dtype=np.int64)
        mask = np.array([e.attention_mask for e in enc], dtype=np.int64)
        feeds = {"input_ids": ids, "attention_mask": mask}
        if "token_type_ids" in self.input_names:
            feeds["token_type_ids"] = np.zeros_like(ids)
        hidden = np.asarray(self.session.run(["last_hidden_state"], feeds)[0], dtype=np.float32)
        if self.spec.pooling == "cls":
            pooled = hidden[:, 0, :]
        else:
            m = mask[..., None].astype(np.float32)
            pooled = (hidden * m).sum(axis=1) / np.clip(m.sum(axis=1), 1e-9, None)
        if self.weight is not None:
            pooled = pooled @ self.weight.T
            if self.bias is not None:
                pooled = pooled + self.bias
        if self.spec.normalize:
            norms = np.linalg.norm(pooled, axis=1, keepdims=True)
            pooled = pooled / np.clip(norms, 1e-12, None)
        if pooled.shape[1] != self.dim:
            raise RuntimeError(f"{self.name}: produced {pooled.shape[1]} dims, expected {self.dim}")
        return pooled.astype(np.float32), int(mask.sum())


def load(
    spec: ModelSpec, model_dir: Path, threads: int | None = None, check: bool = True
) -> OnnxEncoder:
    """Load one model. check=True re-verifies every file's sha256 first (~0.3 s)."""
    if check:
        verify(spec, model_dir)
    opts = ort.SessionOptions()
    opts.intra_op_num_threads = threads or default_threads()
    opts.inter_op_num_threads = 1
    opts.execution_mode = ort.ExecutionMode.ORT_SEQUENTIAL
    opts.graph_optimization_level = ort.GraphOptimizationLevel.ORT_ENABLE_ALL
    # The model directory is read-only in the image; no optimised-model cache.
    session = ort.InferenceSession(
        str(model_dir / spec.onnx), opts, providers=["CPUExecutionProvider"]
    )
    tokenizer = Tokenizer.from_file(str(model_dir / "tokenizer.json"))
    tokenizer.enable_truncation(spec.max_tokens)
    tokenizer.enable_padding(pad_id=0, pad_token="[PAD]")
    weight = bias = None
    if spec.dense:
        tensors = load_safetensors(model_dir / spec.dense)
        weight = tensors["linear.weight"]
        bias = tensors.get("linear.bias")
    return OnnxEncoder(
        spec=spec,
        session=session,
        tokenizer=tokenizer,
        weight=weight,
        bias=bias,
        input_names=frozenset(i.name for i in session.get_inputs()),
    )
