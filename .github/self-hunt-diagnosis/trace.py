from pathlib import Path
import sys
root=Path(sys.argv[1])
def edit(name, edits):
 p=root/name
 txt=p.read_text()
 for before,after in edits:
    assert txt.count(before)==1, (name,before,txt.count(before))
    txt=txt.replace(before,after)
 p.write_text(txt)
edit('internal/gotest/budgeted.go', [
 ('"context"', '"context"\n\t"fmt"\n\t"os"\n\t"path/filepath"\n\t"time"'),
 ('return b.Inner.Run(ctx, spec)', '''if filepath.Base(spec.Package) != "gotest" { return b.Inner.Run(ctx, spec) }
	start := time.Now()
	fmt.Fprintf(os.Stderr, "DIAG START %s run=%d spec=%+v\\n", start.Format(time.RFC3339Nano), b.Budget.Runs(), spec)
	r, err := b.Inner.Run(ctx,spec)
	fmt.Fprintf(os.Stderr,"DIAG END %s regex=%q duration=%s err=%v\\n", time.Now().Format(time.RFC3339Nano), spec.RunRegex, time.Since(start),err)
	return r,err''')])
edit('internal/probe/probe.go', [
 ('"context"', '"context"\n\t"fmt"\n\t"os"\n\t"path/filepath"\n\t"time"'),
 ('w, err := p.Probe(ctx, tgt, runner)', '''if filepath.Base(tgt.Dir)=="gotest" {
		fmt.Fprintf(os.Stderr,"DIAG PROBE %s probe=%s test=%v\\n",time.Now().Format(time.RFC3339Nano),p.Name(),tgt.Test)
	}
	w, err := p.Probe(ctx, tgt, runner)''')])
edit('internal/gotest/compiled.go', [
 ('// Get import path for test2json', '''if timedOut && filepath.Base(spec.Package)=="gotest" {
		fmt.Fprintf(os.Stderr,"DIAG TIMEOUT args=%q stdout=%s stderr=%s\\n",args,stdout.String(),stderr.String())
	}

	// Get import path for test2json''')])
