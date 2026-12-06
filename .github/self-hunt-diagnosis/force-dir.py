from pathlib import Path
p=Path('internal/gotest/compiled_test.go')
s=p.read_text()
s=s.replace('"errors"', '"errors"\n\t"flag"',1)
key='func TestCompiledSynthesizesFailureForOsExit(t *testing.T) {\n\tdir := t.TempDir()'
assert s.count(key)==1
s=s.replace(key,key+'''
	if flag.Lookup("test.shuffle").Value.String() == "13" {
		outer,err:=os.Getwd()
		if err!=nil {t.Fatal(err)}
		c:=&Compiled{Inner:&Exec{}}
		parent,err:=c.binPath(outer,nil)
		if err!=nil {t.Fatal(err)}
		base:=dir
		for i:=0;i<16384;i++ {
			dir=filepath.Join(base,fmt.Sprintf("candidate%d",i))
			child,err:=c.binPath(dir,nil)
			if err!=nil {t.Fatal(err)}
			if binLockPath(child)==binLockPath(parent) {
				if err:=os.Mkdir(dir,0700); err!=nil {t.Fatal(err)}
				fmt.Fprintln(os.Stderr,"forced colliding fixture lease="+binLockPath(child))
				goto selected
			}
		}
		t.Fatal("failed to construct a colliding fixture path")
	selected:
	}
''')
p.write_text(s)
