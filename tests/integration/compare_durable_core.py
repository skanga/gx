"""Run the fx memory-backed durable worker suite against the gx SDK.

Run python3 tests/integration/compare_durable_core.py /path/to/fx
with Node.js installed. No native addon or provider credentials are needed.
"""
import argparse
from pathlib import Path
import shutil
import subprocess
import tempfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("fx", type=Path)
    args = parser.parse_args()
    fixtures = args.fx / "sdk" / "tests"
    sdk = Path(__file__).resolve().parents[2] / "sdk"
    with tempfile.TemporaryDirectory() as directory:
        root = Path(directory)
        tests = root / "tests"
        tests.mkdir()
        for name in ("test-durable-core.mjs", "ui-order-fixtures.mjs"):
            shutil.copyfile(fixtures / name, tests / name)
        # Keep the original imports, including the second-copy test's query.
        (root / "package.json").write_text('{"type":"module"}', encoding="utf-8")
        shutil.copyfile(sdk / "durable.mjs", root / "durable.js")
        shutil.copytree(sdk / "durable", root / "durable", ignore=shutil.ignore_patterns("node_modules"))
        subprocess.run(["node", "tests/test-durable-core.mjs", "memory"], cwd=root, check=True)


if __name__ == "__main__":
    main()
