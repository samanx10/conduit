"""Download the pinned model files and check every hash.

    python -m embedder.fetch                      # every model in models.json into .models/
    python -m embedder.fetch --models leaf-ir --dir /models
    python -m embedder.fetch --verify             # check what is there, download nothing

Anonymous Hugging Face download at the pinned revision. A file is written to a
temporary name and renamed only after its sha256 matches, so an interrupted or
tampered download never sits where the server would load it. Files already
present with the right hash are kept: a CI cache restore makes this a no-op.
Standard library only (the image's download stage has nothing else).
"""

from __future__ import annotations

import argparse
import hashlib
import os
import sys
import urllib.request
from pathlib import Path

from embedder.manifest import ChecksumError, ModelSpec, load_manifest, sha256_file, verify

DEFAULT_DIR = Path(__file__).resolve().parent.parent / ".models"
HF_BASE = os.environ.get("HF_ENDPOINT", "https://huggingface.co")


def model_dir(root: Path, spec: ModelSpec) -> Path:
    return root / spec.name


def fetch_file(url: str, dest: Path, want: str) -> None:
    dest.parent.mkdir(parents=True, exist_ok=True)
    tmp = dest.with_name(dest.name + ".part")
    h = hashlib.sha256()
    req = urllib.request.Request(url, headers={"User-Agent": "conduit-embedder-fetch"})
    with urllib.request.urlopen(req, timeout=60) as resp, tmp.open("wb") as out:
        for block in iter(lambda: resp.read(1 << 20), b""):
            h.update(block)
            out.write(block)
    got = h.hexdigest()
    if got != want:
        tmp.unlink(missing_ok=True)
        raise ChecksumError(f"{url}: sha256 {got}, pinned {want}")
    tmp.replace(dest)


def fetch(spec: ModelSpec, root: Path) -> Path:
    target = model_dir(root, spec)
    for rel, want in spec.files.items():
        dest = target / rel
        if dest.is_file() and sha256_file(dest) == want:
            continue
        url = f"{HF_BASE}/{spec.repo}/resolve/{spec.revision}/{rel}"
        print(f"fetch {spec.name}: {rel}", file=sys.stderr)
        fetch_file(url, dest, want)
    verify(spec, target)
    return target


def main() -> int:
    parser = argparse.ArgumentParser(description="Download and verify embedder models")
    parser.add_argument("--models", default="", help="comma list (default: all in models.json)")
    parser.add_argument(
        "--dir", type=Path, default=Path(os.environ.get("EMBEDDER_MODEL_DIR", DEFAULT_DIR))
    )
    parser.add_argument("--verify", action="store_true", help="only check the files present")
    args = parser.parse_args()

    manifest = load_manifest()
    names = [n.strip() for n in args.models.split(",") if n.strip()] or list(manifest)
    for name in names:
        if name not in manifest:
            print(
                f"unknown model {name!r} (models.json has {', '.join(manifest)})", file=sys.stderr
            )
            return 2
        spec = manifest[name]
        try:
            if args.verify:
                verify(spec, model_dir(args.dir, spec))
            else:
                fetch(spec, args.dir)
        except ChecksumError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 1
        print(f"{name}: ok ({spec.id})", file=sys.stderr)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
