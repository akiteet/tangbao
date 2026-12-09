"""Measure native ADE frames, database driver calls, and direct Go child starts.

From the repository root, run python scripts/measure_ade.py --tasks 48 --samples 3.
Requires the Oh My Pi CLI on PATH. No prompt is sent. Uses temporary databases,
a temporary Go build overlay, and the local machine's installed CLI discovery.
"""
import argparse
import collections
import json
import os
from pathlib import Path
import re
import statistics
import subprocess
import tempfile

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--checkout", type=Path, help="Measure a separate clean checkout of baseline 919e422")
parser.add_argument("--tasks", type=int, default=48)
parser.add_argument("--samples", type=int, default=3)
args = parser.parse_args()
if min(args.tasks, args.samples) < 1:
    parser.error("tasks and samples must be positive")

root = Path(__file__).resolve().parents[1]
source = root
if args.checkout:
    root = args.checkout.resolve()
    commit = subprocess.check_output(["git", "rev-parse", "--short=7", "HEAD"], cwd=root, text=True).strip()
    if commit != "919e422":
        parser.error("--checkout must reference the 919e422 baseline")
goroot = Path(subprocess.check_output(["go", "env", "GOROOT"], cwd=root, text=True).strip())
samples = collections.defaultdict(list)
with tempfile.TemporaryDirectory() as tmp:
    replace = {}
    for file, patterns in {
        "database/sql/sql.go": [(r"^func \(db \*DB\) (?:queryDC|execDC)\([^\n]+ \{$", "ADE_SQL", 2)],
        "os/exec/exec.go": [(r"^\s*started = true$", "ADE_PROC", 1)],
    }.items():
        src = goroot / "src" / file
        code = src.read_text(encoding="utf-8")
        for pattern, marker, expected in patterns:
            code, count = re.subn(pattern, lambda m: m[0] + '\n\tprintln("' + marker + '")', code, flags=re.M)
            if count != expected:
                raise RuntimeError(f"unsupported Go instrumentation site {src}: {count}")
        dest = Path(tmp) / src.name
        dest.write_text(code, encoding="utf-8")
        replace[str(src)] = str(dest)
    if args.checkout:
        # The old picker has one synchronous publication. Drive its existing
        # method on the test UI queue, using the same clicks and ready conditions.
        fixture = "adapters/nativeui/ade_measure_test.go"
        original = (source / fixture).read_text(encoding="utf-8").split("const measureStartLabel", 1)[0]
        original += 'const measureStartLabel = "新建 Oh My Pi 标签"\nfunc selectMeasureEngine(t *testing.T, view *ui.Tester,_ *App) { has(t, view, measureStartLabel) }\n'
        old = Path(tmp) / "ade_measure_test.go"
        old.write_text(original + """
func (a *App) beginCodeEngineRefresh(force bool, post func(func()), _ bool) {
    a.code.enginesLoading = true
    post(func(){ a.refreshCodeEngines(force) })
}
""", encoding="utf-8")
        replace[str(root / fixture)] = str(old)
    overlay = Path(tmp) / "overlay.json"
    overlay.write_text(json.dumps({"Replace": replace}), encoding="utf-8")
    binary = Path(tmp) / ("ade.test.exe" if os.name == "nt" else "ade.test")
    subprocess.run(["go", "test", "-c", "-vet=off", "-overlay", str(overlay), "-tags", "ade_measure",
                    "./adapters/nativeui", "-o", str(binary)], cwd=root, check=True)
    for i in range(args.samples):
        pair = Path(tmp) / str(i)
        pair.mkdir()
        for state in ("cold", "restart"):
            env = {**os.environ, "ADE_MEASURE_TASKS": str(args.tasks),
                   "ADE_MEASURE_STATE": state, "ADE_MEASURE_DIR": str(pair)}
            cmd = [str(binary), "-test.run=^TestADEMeasurement$", "-test.v"]
            proc = subprocess.run(cmd, cwd=root, env=env,
                                  stdout=subprocess.PIPE, stderr=subprocess.STDOUT, encoding="utf-8", errors="replace")
            if proc.returncode:
                raise SystemExit("\n".join(s for s in proc.stdout.splitlines() if s not in ("ADE_SQL", "ADE_PROC"))[-8000:])
            phase = None
            for line in proc.stdout.splitlines():
                if line.startswith("ADE_BEGIN "):
                    _, state, phase = line.split()
                    sql = children = 0
                elif phase and line == "ADE_SQL":
                    sql += 1
                elif phase and line == "ADE_PROC":
                    children += 1
                elif line.startswith("ADE_END "):
                    _, state, phase, ms = line.split()
                    samples[state, phase].append((float(ms), sql, children))
                    print(f"{i+1} {state} {phase}: {ms} ms, SQL {sql}, direct children {children}", flush=True)
                    phase = None
        if sum(map(len, samples.values())) != (i+1)*6:
            raise RuntimeError("incomplete measurement")
for key, values in samples.items():
    print(*key, "median(ms,SQL,children)", *(statistics.median(col) for col in zip(*values)))
