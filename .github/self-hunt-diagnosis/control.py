from contextlib import ExitStack
import fcntl
import os
from pathlib import Path
import subprocess
import sys
import tempfile

root = Path(sys.argv[1])
for name in ('TestCompiledIgnoresResultShapedTestOutput', 'TestCompiledSynthesizesFailureForOsExit'):
    for rev in ('baseline', 'candidate'):
        for held in (False, True):
            with tempfile.TemporaryDirectory(dir=root) as directory, ExitStack() as handles:
                cache=Path(directory)/'go-flake-hunter'/'testbin'
                cache.mkdir(parents=True)
                if held:
                    for i in range(256):
                        lock=handles.enter_context((cache/f'.lease-{i:02x}').open('wb'))
                        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
                # Only the experimental arm owns the lease buckets. The Go
                # build cache and the exact fixture test are otherwise shared.
                env=dict(os.environ,XDG_CACHE_HOME=directory)
                cmd=[str(root/f'gotest-{rev}'), '-test.run=^'+name+'$', '-test.short', '-test.count=3', '-test.timeout=8s', '-test.v']
                log=root/'evidence'/f'{name}-{rev}-held{int(held)}.txt'
                with log.open('wb') as out:
                    result=subprocess.run(cmd,cwd=root/rev/'internal/gotest',env=env,stdout=out,stderr=subprocess.STDOUT,timeout=20)
                text=log.read_text(errors='replace')
                print(name,rev,'held='+str(held),'exit='+str(result.returncode),flush=True)
                if held:
                    assert result.returncode==2 and 'panic: test timed out' in text and 'policy.LockFile' in text, text
                else:
                    assert result.returncode==0 and text.count('--- PASS: '+name)==3, text
