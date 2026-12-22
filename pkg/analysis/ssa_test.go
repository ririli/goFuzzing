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
var once sync.Once
var wg sync.WaitGroup
var typed atomic.Int64
var pool sync.Pool
var Y int
func load(){_ = atomic.LoadInt64(&counter)}
func store(){atomic.StoreInt64(&counter,1)}
func onlyX(){mu.Lock(); X++; mu.Unlock()}
func onlyY(){mu.Lock(); Y++; mu.Unlock()}
func withOnce(){once.Do(func(){X++})}
func withDynamic(f func()){once.Do(f)}
func wait(){wg.Add(1);wg.Done();wg.Wait()}
func typedLoad(){_ = typed.Load()}
func typedStore(){typed.Store(1)}
func usePool(){_ = pool.Get()}
func mixed(f func()){X++;f()}
func nested(){go onlyX()}
func parent(){go pure(X)}
func arithmetic(n int){for i:=0;i<n;i++{_ = n/i}}
func recv(c chan int){<-c;close(c)}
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
 go load()
 go store()
 go onlyY()
 go withOnce()
 go withDynamic(f)
 go wait()
 go typedLoad()
 go typedStore()
 go usePool()
 go mixed(f)
 go nested()
 go parent()
 go arithmetic(4)
 go recv(make(chan int))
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

// Distinct index instructions still require a lookup each, even with the
// address cache. The old 10,000 step limit would miss the final call.
func TestSiteBudgetReachesLateCall(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "sample.go")
	code := "package sample\nvar x [1]int\nvar y int\nfunc tail(){y++}\nfunc work(){\n" +
		strings.Repeat("x[0]++\n", 11000) + "tail()\n}\nfunc start(){go work(); go tail()}\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module sample\n\ngo 1.25.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte(code), 0644); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "summary.json")
	if err := Analyze(dir, file); err != nil {
		t.Fatal(err)
	}
	m, _, err := read(file)
	if err != nil {
		t.Fatal(err)
	}
	work := m.Sites[m.key(src, strings.Index(code, "go work()"))]
	tail := m.Sites[m.key(src, strings.Index(code, "go tail()"))]
	if Decision(work, tail) != "direct" || len(work.Unknown) != 0 {
		t.Fatalf("late call lost or incomplete: work=%+v tail=%+v", work, tail)
	}
}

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
	if len(pure.Unknown) != 0 || len(pure.Reads) != 0 {
		t.Fatalf("argument charged to child: %+v", pure)
	}
	for _, tc := range []struct{ a, b, want string }{
		{"write(p)", "read(&x)", "direct"},
		{"write(p)", "read(&y)", "direct"},
		{"func(){x++", "read(&x)", "direct"},
		{"later(&x)", "read(&x)", "direct"},
		{"later(&x)", "nest(&x)", "independent"},
		{"pure(X)", "read(&x)", "independent"},
		{"pure(i)", "pure(i)", "independent"},
		{"pure(X)", "send(", "independent"},
		{"pure(X)", "f()", "unknown"},
		{"pure(X)", "recursive()", "independent"},
		{"pure(X)", "spawnUnknown(", "independent"},
		{"whole(", "viaField(", "direct"},
		{"set(m)", "get(m)", "direct"},
		{"pure(X)", "func(){panic", "independent"},
		{"func(){_ = X}", "func(){_ = X+", "independent"},
		{"onlyX()", "onlyY()", "independent"},
		{"onlyX()", "nested()", "independent"},
		{"onlyX()", "parent()", "direct"},
		{"onlyX()", "withOnce()", "direct"},
		{"onlyX()", "mixed(", "direct"},
		{"onlyY()", "mixed(", "unknown"},
		{"lock()", "withDynamic(", "unknown"},
		{"lock()", "usePool()", "independent"},
		{"lock()", "wait()", "independent"},
		{"typedLoad()", "typedStore()", "direct"},
		{"typedStore()", "load()", "independent"},
		{"read(p)", "pure(X)", "independent"},
		{"read(p)", "read(&x)", "independent"},
		{"read(p)", "write(p)", "unknown"},
		{"onlyX()", "func(){s:=", "direct"},
		{"onlyY()", "func(){s:=", "independent"},
		{"lock()", "arithmetic(", "independent"},
		{"send(", "recv(", "independent"},
		{"load()", "load()", "independent"},
		{"store()", "load()", "direct"},
		{"store()", "store()", "direct"},
		{"atom()", "load()", "direct"},
	} {
		if got := Decision(site(tc.a), site(tc.b)); got != tc.want {
			t.Errorf("%s / %s: %s, want %s; %+v %+v", tc.a, tc.b, got, tc.want, site(tc.a), site(tc.b))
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
	if err != nil || index.Sites[123] == nil || index.Sites[124] != nil {
		t.Fatalf("mapping: %+v %v", index, err)
	}
	legacy := filepath.Join(dir, "legacy.json")
	m.Version = Version - 1
	if err := m.Save(legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(legacy, bin); err == nil {
		t.Fatal("legacy SSA manifest accepted")
	}
	put(bin, "other")
	if _, err := Load(file, bin); err == nil {
		t.Fatal("stale binary accepted")
	}
}
