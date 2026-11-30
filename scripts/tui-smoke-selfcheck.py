#!/usr/bin/env python3
"""Ownership self-check for the smoke test's leftover detection.

Runs three helpers:
  decoy    - an unrelated process whose command line contains the marker
  ours     - a session leader with a child, started the way the smoke test does
A text-matching check would kill the decoy. The group check must not.
"""
import importlib.util
import os
import signal
import subprocess
import sys
import time

MARKER = "GFH_TUISMOKE_MARKER_7C"
HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("smoke", os.path.join(HERE, "tui-smoke.py"))
assert spec and spec.loader
smoke = importlib.util.module_from_spec(spec)
spec.loader.exec_module(smoke)

fails = []


def ps_rows():
    done = subprocess.run(["ps", "-eo", "pid=,command="], capture_output=True, text=True)
    if done.returncode != 0:
        return None
    rows = []
    for line in done.stdout.splitlines():
        pid, _, command = line.strip().partition(" ")
        if pid.isdigit():
            rows.append((int(pid), command))
    return rows


# 1. Decoy: unrelated process, marker in the command line, not our group.
decoy = subprocess.Popen(["bash", "-c", f"sleep 30; : {MARKER}"],
                         stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
time.sleep(0.3)
hits, err = smoke.group_members(decoy.pid)
text_hits = [pid for pid, cmd in (ps_rows() or []) if MARKER in cmd]
print(f"decoy pid={decoy.pid} group-listing={hits} ps_err={err}")
print(f"command-line matching WOULD have selected {text_hits} - that is why text is not ownership")
if not text_hits:
    fails.append("decoy not visible to ps; the experiment proves nothing")

# 2. Ours: same start the Terminal uses, with a child that outlives the parent.
ours = subprocess.Popen(["bash", "-c", "sleep 30 & sleep 30"],
                        start_new_session=True,
                        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
time.sleep(0.4)
ours_members, _ = smoke.group_members(ours.pid)
print(f"ours pgid={ours.pid} members={ours_members}")
if not ours_members or len(ours_members) < 2:
    fails.append("our group should hold the leader and its child")

# 3. The decoy must survive a check aimed at our group.
try:
    smoke.assert_no_leftover_processes(ours, timeout=1)
    fails.append("a live group must raise")
except AssertionError as err:
    print(f"ours: raised with evidence -> {str(err)[:110]}")
if decoy.poll() is not None:
    fails.append("DECOY WAS KILLED: text match still drives the kill")
else:
    print("decoy survived our group's cleanup")

# Our group must be gone now.
if smoke.group_alive(ours.pid):
    # Our leader was reaped; the child keeps the group id alive only until SIGKILL.
    time.sleep(0.5)
if smoke.group_alive(ours.pid):
    fails.append("our own group survived its own SIGKILL")

# 4. A quiet group passes.
quiet = subprocess.Popen(["bash", "-c", "true"], start_new_session=True)
quiet.wait()
try:
    smoke.assert_no_leftover_processes(quiet, timeout=2)
    print("quiet group: no false positive")
except AssertionError as err:
    fails.append(f"a finished group must pass: {err}")

decoy.kill()
decoy.wait()
try:
    ours.kill()
except ProcessLookupError:
    pass

print("RESULT:", "PASS" if not fails else "FAIL " + "; ".join(fails))
sys.exit(0 if not fails else 1)
