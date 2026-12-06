import fcntl
import os
from pathlib import Path
import signal
import subprocess
import sys
import time

stage=Path(sys.argv[1])
pkg=(Path.cwd()/'internal/gotest').resolve()
evidence=stage/'evidence'
evidence.mkdir()
cache=stage/'xdg/go-flake-hunter/testbin'
cache.mkdir(parents=True)
digest=14695981039346656037
for value in os.fsencode(pkg)+b'\0':
    digest=((digest^value)*1099511628211)&0xffffffffffffffff
lease=cache/f'.lease-{digest&255:02x}'
env=dict(os.environ,XDG_CACHE_HOME=str(stage/'xdg'))
env['GOCACHE']=subprocess.check_output(['go','env','GOCACHE'],text=True).strip()
with lease.open('wb') as handle,(evidence/'test.log').open('wb') as log:
    fcntl.flock(handle,fcntl.LOCK_EX|fcntl.LOCK_NB)
    args=[str(stage/'gotest'),'-test.short','-test.count=400','-test.timeout=8m','-test.v',
          '-test.run=^TestCompiled(IgnoresResultShapedTestOutput|SynthesizesFailureForOsExit)$']
    p=subprocess.Popen(args,cwd=pkg,stdout=log,stderr=subprocess.STDOUT,env=env)
    found=False
    clock=time.monotonic()
    while p.poll() is None and time.monotonic()-clock<450:
        for fd in Path(f'/proc/{p.pid}/fd').glob('*'):
            try:
                dest=os.readlink(fd)
            except OSError:
                continue
            if dest==str(lease):
                snapshot=f'pid={p.pid} fd={fd.name} shared lease={dest} package={pkg} args={args}\n'
                (evidence/'collision.txt').write_text(snapshot)
                print(snapshot,flush=True)
                p.send_signal(signal.SIGQUIT)
                found=True
                break
        if found:
            break
        time.sleep(.05)
    try:
        p.wait(timeout=5)
    except subprocess.TimeoutExpired:
        p.kill()
        p.wait()
    (evidence/'exit.txt').write_text(f'collision={found} test_exit={p.returncode}\n')
    if found:
        assert 'policy.LockFile' in (evidence/'test.log').read_text(errors='replace')
    elif p.returncode != 0:
        raise SystemExit(f'test exited unexpectedly: {p.returncode}')
