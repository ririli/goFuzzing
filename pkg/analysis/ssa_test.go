package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const program = `package sample

import ("sync"; "sync/atomic")
var X int
var mu sync.Mutex
var counter int64
func lock(){mu.Lock();mu.Unlock()}
func atom(){atomic.AddInt64(&counter,1)}
func set(m map[int]int){m[0]=1}
func get(m map[int]int){_ = m[1]}
func whole(b *box){*b=box{}}
func viaField(b *box){_=b.v}
func recursive(){recursive()}
func spawnUnknown(f func()){go f()}
type box struct { v int }
func write(p *int){*p=1}
func read(q *int){_ = *q}
func pure(n int)int{return n*2+1}
func send(c chan int){c<-1}
func later(p *int){defer write(p)}
func nest(p *int){go func(){go read(p)}()}
func launch(flag bool, f func(), c chan int){
 x,y:=0,0
 p:=&x
 if flag {p=&y}
 go write(p)
 go read(&x)
 go read(&y)
 go pure(X)
 go func(){x++}()
 go later(&x)
 go nest(&x)
 go send(make(chan int,1))
 go f()
 go lock()
 go atom()
 go recursive()
 go spawnUnknown(f)
 b:=new(box)
 go whole(b)
 go viaField(b)
 m:=make(map[int]int)
 go set(m)
 go get(m)
 go func(){panic("unsafe")}()
 go func(){_ = X}()
 go func(){_ = X+1}()
 go func(){s:=make([]int,1);s[0]=X}()
 for i:=0;i<2;i++ {go pure(i)}
}
`

func TestSummaryAndBuildBinding(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "sample_test.go")
	file := filepath.Join(dir, "summary.json")
	put := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(dir, "go.mod"), "module sample\n\ngo 1.25.0\n")
	put(src, program)
	if err := Analyze(dir, file); err != nil {
		t.Fatal(err)
	}
	m, err := ForStage(file, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	site := func(text string) *Summary {
		t.Helper()
		offset := strings.Index(program, "go "+text)
		s := m.Sites[m.key(src, offset)]
		if s == nil {
			t.Fatalf("no summary for %s (%d sites)", text, len(m.Sites))
		}
		return s
	}
	pure := site("pure(X)")
	x := site("read(&x)")
	if !pure.Local || len(pure.Reads) != 0 {
		t.Fatalf("argument charged to child: %+v", pure)
	}
	for _, tc := range []struct{ a, b, want string }{
		{"write(p)", "read(&x)", "direct"},
		{"write(p)", "read(&y)", "direct"},
		{"func(){x++", "read(&x)", "direct"},
		{"later(&x)", "read(&x)", "direct"},
		{"later(&x)", "nest(&x)", "subtree"},
		{"pure(X)", "read(&x)", "local"},
		{"pure(i)", "pure(i)", "local"},
		{"pure(X)", "send(", "sync"},
		{"pure(X)", "f()", "unknown"},
		{"pure(X)", "recursive()", "unknown"},
		{"pure(X)", "spawnUnknown(", "unknown"},
		{"whole(", "viaField(", "direct"},
		{"set(m)", "get(m)", "direct"},
		{"pure(X)", "func(){panic", "unknown"},
		{"func(){_ = X}", "func(){_ = X+", "indirect"},
	} {
		if got := Decision(site(tc.a), site(tc.b)); got != tc.want {
			t.Errorf("%s / %s: %s, want %s; %+v %+v", tc.a, tc.b, got, tc.want, site(tc.a), site(tc.b))
		}
	}
	for _, name := range []string{"lock()", "atom()"} {
		if s := site(name); len(s.Sync) == 0 || s.Local {
			t.Fatalf("missed sync in %s: %+v", name, s)
		}
	}
	if Decision(nil, x) != "missing" {
		t.Fatal("missing mapping pruned")
	}
	put(src, program+"\n")
	if _, err := ForStage(file, dir, true); err == nil {
		t.Fatal("stale source accepted")
	}
	m.Bind(src, strings.Index(program, "go pure(X)"), 123)
	m.Bind(src, strings.Index(program, "go pure(X)"), 124)
	m.Bind(src, strings.Index(program, "go read(&x)"), 124)
	if err := m.FinishInstrumentation(file); err != nil {
		t.Fatal(err)
	}
	m, err = ForStage(file, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "synthetic.test")
	put(bin, "first")
	if err := m.AddBinary(bin); err != nil {
		t.Fatal(err)
	}
	if err := m.Save(file); err != nil {
		t.Fatal(err)
	}
	index, err := Load(file, bin)
	if err != nil || !index.Sites[123].Local || index.Sites[124] != nil {
		t.Fatalf("mapping: %+v %v", index, err)
	}
	put(bin, "other")
	if _, err := Load(file, bin); err == nil {
		t.Fatal("stale binary accepted")
	}
}
