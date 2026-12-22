package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDirectionalUncertainty(t *testing.T) {
	read, write := newSummary(), newSummary()
	read.Unknown[unknownRead+"x"] = true
	write.Unknown[unknownWrite+"x"] = true
	empty := newSummary()
	known := newSummary()
	known.Reads["x"] = true
	for _, tc := range []struct {
		a, b *Summary
		want string
	}{
		{read, read, "independent"}, {read, known, "independent"},
		{write, empty, "independent"}, {write, known, "unknown"},
		{read, write, "unknown"}, {write, write, "unknown"},
		{uncertain("budget"), empty, "unknown"},
		{uncertain("dynamic-or-builtin:f"), read, "unknown"},
		{uncertain("unresolved:legacy"), empty, "unknown"},
	} {
		if Decision(tc.a, tc.b) != tc.want || Decision(tc.b, tc.a) != tc.want {
			t.Errorf("asymmetric or wrong decision for %+v / %+v, want %s", tc.a, tc.b, tc.want)
		}
	}
}

func TestV6DataFlow(t *testing.T) {
	const code = `package sample
var x,y int
var z bool
func readUnknown(p *int){_=*p}
var published []int
type box struct { work func(); ptr *int }
func factory(p *int) (int,func()) {return 1,func(){*p=1}}
func invoke(f func()){f()}
type runner interface {run()}
type job struct { count int }
func(j *job) run(){j.count++}
func getRunner(j *job)(int,runner){return 0,j}
func forward(r runner){r.run()}
var a,b job
func local(n int){m:=make(map[int]int);m[1]=2;s:=make([]int,n);s[0]=m[1];copy(s,s)}
func publish(){s:=make([]int,2);s[0]=1; published=s}
func pass(p *int){*p=1}
func fresh()*int{return new(int)}
var alias *int
func shared()*int{p:=new(int);alias=p;return p}
func viaField(){ b:=box{ptr:&x}; *b.ptr=2 }
func send(out chan []int){s:=make([]int,2);s[0]=1;out<-s}
func both(flag bool) func(){if flag{return func(){x++}};return func(){y++}}
func loop(n int){p,q:=&x,&y;for i:=0;i<n;i++{p,q=q,p};*p=1}
func launch(arg *int,flag bool, f func(),out chan []int) {
 _,start:=factory(&x)
 _,other:=factory(&y)
 go start()
 _,r:=getRunner(&a)
 _,s:=getRunner(&b)
 go r.run()
 go forward(s)
 go func(){_=a.count}()
 go func(){_=b.count}()
 go readUnknown(arg)
 go func(){z=true}()
 first,second:=fresh(),fresh()
 go pass(first)
 go pass(second)
 go viaField()
 go pass(shared())
 go func(){*alias=2}()
 go invoke(other)
 go func(){_=x}()
 go func(){_=y}()
 go local(5)
 go publish()
 go send(out)
 go loop(3)
 cb:=both(flag)
 go cb()
 b:=box{work:func(){x++}}
 go b.work()
 ch:=make(chan func(),2)
 ch<-func(){y++}
 received,ok:=<-ch
 if ok {go received()}
 open:=make(chan func(),2)
 open<-func(){x++}
 open<-f
 mixed:=<-open
 go mixed()
 var conditional func()
 if flag{conditional=start}else{conditional=f}
 go conditional()
 go func(){a:=new(int);*a=1;go pass(a)}()
}
`
	dir := t.TempDir()
	src := filepath.Join(dir, "sample.go")
	file := filepath.Join(dir, "manifest.json")
	for path, data := range map[string]string{src: code, filepath.Join(dir, "go.mod"): "module sample\n\ngo 1.25.0\n"} {
		if err := os.WriteFile(path, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := Analyze(dir, file); err != nil {
		t.Fatal(err)
	}
	m, _, err := read(file)
	if err != nil {
		t.Fatal(err)
	}
	site := func(name string) *Summary {
		t.Helper()
		s := m.Sites[m.key(src, strings.Index(code, "go "+name))]
		if s == nil {
			t.Fatalf("missing site %s", name)
		}
		return s
	}
	for _, tc := range []struct{ site, x, y string }{
		{"start()", "direct", "independent"},
		{"viaField()", "direct", "independent"},
		{"invoke(other)", "independent", "direct"},
		{"b.work()", "direct", "independent"},
		{"received()", "independent", "direct"},
		{"cb()", "direct", "direct"},
		{"loop(3)", "direct", "direct"},
	} {
		s := site(tc.site)
		if Decision(s, site("func(){_=x}")) != tc.x || Decision(s, site("func(){_=y}")) != tc.y || len(s.Unknown) > 0 {
			t.Errorf("%s: unexpected summary %+v", tc.site, s)
		}
	}
	if Decision(site("r.run()"), site("func(){_=a.count")) != "direct" ||
		Decision(site("forward(s)"), site("func(){_=b.count")) != "direct" ||
		Decision(site("r.run()"), site("forward(s)")) != "independent" {
		t.Errorf("lost concrete returned receivers: %+v / %+v", site("r.run()"), site("forward(s)"))
	}
	if Decision(site("readUnknown("), site("func(){z=true")) != "independent" || Decision(site("readUnknown("), site("pass(first)")) != "unknown" {
		t.Error("unknown pointer lost its scalar access type")
	}
	if Decision(site("pass(first)"), site("pass(second)")) != "independent" || Decision(site("pass(first)"), site("pass(first)")) != "direct" {
		t.Error("wrong fresh allocation context")
	}
	if Decision(site("pass(shared())"), site("func(){*alias")) == "independent" {
		t.Error("split an escaped allocation")
	}
	for _, name := range []string{"mixed()", "conditional()"} {
		if len(site(name).Unknown) == 0 {
			t.Errorf("ignored opaque alternative in %s", name)
		}
	}
	if s := site("local("); len(s.Unknown)+len(s.Writes)+len(s.Reads) != 0 {
		t.Errorf("local memory leaked: %+v", s)
	}
	for _, name := range []string{"publish()", "send(out)", "func(){a:=new"} {
		found := false
		for loc := range site(name).Writes {
			if strings.HasPrefix(loc, "alloc:") {
				found = true
			}
		}
		if !found {
			t.Errorf("lost shared allocation in %s: %+v", name, site(name))
		}
	}
}
