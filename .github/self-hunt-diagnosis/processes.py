import datetime, os, subprocess, sys, time
from pathlib import Path
root=int(sys.argv[1])
with open(sys.argv[2],"w") as out:
 while Path(f'/proc/{root}').exists():
    active={root}
    rows=[]
    for row in subprocess.check_output(['ps','-eo','pid=,ppid=,pgid=,state=,wchan:32=,etimes=,args='],text=True).splitlines():
        fields=row.split(None,6)
        if len(fields)==7:
            rows.append((int(fields[0]),int(fields[1]),row))
    while True:
        additions={pid for pid,ppid,_ in rows if ppid in active}
        if additions <= active:
            break
        active |= additions
    out.write(str(datetime.datetime.now(datetime.timezone.utc))+'\n')
    for pid,_,row in rows:
        if pid not in active:
            continue
        out.write(row+'\n')
        if pid == root or 'go-flake-hunter/testbin' in row:
            for fd in Path(f'/proc/{pid}/fd').glob('*'):
                try:
                    target=os.readlink(fd)
                except OSError:
                    continue
                if '.lease-' in target:
                    out.write(f'  fd {fd.name} {target}\n')
    out.flush()
    time.sleep(3)
