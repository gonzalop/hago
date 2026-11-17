"""Print a table from testdata/golden/template/_summary.json."""

import json
import sys


def main(path: str) -> None:
    """Print per-file case counts."""
    with open(path, encoding="utf-8") as fh:
        summary = json.load(fh)
    print(f"{'file':34} {'cases':>6} {'errors':>6} {'fixtures':>8}")
    for name, info in summary["files"].items():
        print(f"{name:34} {info['cases']:6} {info['errors']:6} {info['fixtures']:8}")
    print(f"{'total':34} {summary['total_cases']:6}")
    print(
        f"tests collected: {summary['tests_collected']}, "
        f"not passed (dropped): {len(summary['tests_not_passed'])}, "
        f"passed without any render: {len(summary['tests_without_captures'])}"
    )


if __name__ == "__main__":
    main(sys.argv[1])
