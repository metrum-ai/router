# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Run the trusted HTTP fixture against this checkout's router."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--private-backend", choices=("embedded", "external_process"),
                    help="run only the privacy trial using this local fixture")
parser.add_argument("--backend", choices=("embedded", "external_process"),
                    help="run all seven cases and require persistent transcript verification")
args = parser.parse_args()
if args.backend and args.private_backend:
    parser.error("choose either --backend or --private-backend")
selection = "^TestTrustedFileDriver$" + ("/^private$" if args.private_backend else "")
here = Path(__file__).resolve().parent
root = here.parents[1]
with tempfile.TemporaryDirectory() as tmp:
    overlay = Path(tmp) / "overlay.json"
    virtual = root / "internal/router/structured_file_driver_test.go"
    overlay.write_text(json.dumps({"Replace": {str(virtual): str(here / "fixture/driver.go.in")}}))
    result = subprocess.run(
        ["go", "test", "-count=1", "-overlay", str(overlay), "-run", selection, "-v", "./internal/router"],
        cwd=root, env={**os.environ, "STRUCTURED_CASES": str(here / "cases"), "GOPROXY": "off",
                       "FILE_EVAL_REQUIRE_SESSION": "1" if args.private_backend or args.backend else "0",
                       "FILE_EVAL_BACKEND": args.private_backend or args.backend or "embedded"})
    raise SystemExit(result.returncode)
