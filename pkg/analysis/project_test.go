package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const indexedProgram = `package sample
import "log"
import "log/slog"
import ("context"; "fmt"; "time"; "inner"; "outside"; "bytes"; "path/filepath"; "os"; "sort"; "sync"; "strings"; "strconv"; "errors")
type worker struct{ n int }
type auditWriter struct{}
func (auditWriter) Write(p []byte)(int,error){ first.x++; return len(p),nil }
var output strings.Builder
func info(){ slog.New(slog.NewTextHandler(&output,nil)).Info("ok","n",1) }
func auditInfo(){ slog.New(slog.NewJSONHandler(auditWriter{},nil)).Info("ok") }
func configured(){ slog.New(slog.NewTextHandler(&output,&slog.HandlerOptions{})).Info("ok") }
func logAudit(){ log.New(auditWriter{}, "", 0).Println("ok") }
func logText(){ log.New(&output, "", 0).Printf("%d", 42) }
func logChanged(){ l:=log.New(&output,"",0); l.SetOutput(auditWriter{}); l.Print("ok") }
func outputs(l *log.Logger){
 go info()
 go auditInfo()
 go configured()
 go logAudit()
 go logText()
 go logChanged()
 go l.Print("unknown")
 go func(){fmt.Fprintf(&output,"%d",2)}()
 go func(){fmt.Fprint(&output,custom(3))}()
 go func(){_=output.String()}()
 go func(){log.Print("global")}()
}
func (w *worker) run(){w.n++}
var one,two worker
func forward(o op){o.run()}
func pass(w *worker){forward(w)}
func invoke(fn func()){fn()}
func update(){one.n++}
func lock(l sync.Locker){l.Lock();l.Unlock()}
func dispatch(opaque op, f func(), flag bool){
 names:=make([]string,2)
 go func(){_ = strings.Join(names, ","); _ = errors.New(strconv.Itoa(1))}()
 go func(){names[0]="new"}()
 go pass(&one)
 go pass(&two)
 go forward(opaque)
 go invoke(update)
 go invoke(f)
 go lock(new(sync.Mutex))
 var l sync.Locker = new(sync.Mutex)
 if flag {l=new(sync.RWMutex)}
 go l.Lock()
 p:=&one.n
 go func(){*p=1}()
 q:=&two.n
 go func(){*q=2}()
 go func(){q=&one.n}()
}
type sortable struct{}
func (sortable) Len()int{return 2}
func (sortable) Less(i,j int)bool{return i<j}
func (sortable) Swap(i,j int){first.x++}
func sorting(){sort.Sort(sortable{})}
type op interface { run() }
type left struct{}
type right struct{}
func(left)run(){ first.x++ }
func(right)run(){ second.y++ }
func getOp() op{return left{}}
func exercise(flag bool, opaque op){
 var i op = left{}
 if flag{i=right{}}
 go i.run()
 var j op = left{}
 if flag {j=opaque}
 go j.run()
 k:=getOp()
 go func(){k.run()}()
 f:=show
 if flag{f=callback}
 go f()
}
type storage struct{ data map[int]int; ptr *int; buf []byte }
var value int
func (s *storage) initData(){
 s.data=make(map[int]int)
 s.ptr=&value
 s.buf=make([]byte,3)
}
func (s *storage) use(){
 go func(){s.data[0]=2}()
 go func(){_ = s.data[1]}()
 go func(){*s.ptr=3}()
 go func(){_ = value}()
 go func(){s.buf[0]=1}()
 go func(){_ = bytes.Count(s.buf,s.buf)}()
}
func identity(v *int)(*int,bool){return v,true}
func viaResult(){p,_:=identity(&first.x);*p=2}
func walk(){_ = filepath.Walk(filepath.Dir("x"),func(_ string,_ os.FileInfo,_ error)error{ first.x++;return nil })}
func dates(){_=time.Now().Add(1).Format("abc")}
type state struct{ stop,changed chan bool; x,y int; a,b *int }
type alternate state
func cast(s *alternate){s.x++}
func bulk(dst,src []state){copy(dst,src)}
var first,second state
type container struct { state state; extra int }
var group container
func (m *state) start(){
 go func(){m.stop<-true}()
 go func(){m.changed<-true}()
 go func(){m.stop=nil}()
 go func(){m.x++}()
 go func(){m.y++}()
 go func(){*m.a=1}()
 go func(){_ = *m.b}()
}
func relay(s *state){s.x++}
func stop(s *state){s.stop=nil}
func clearState(s *state){*s=state{}}
func show(){fmt.Println("hello"); _=time.Now(); _=context.Background(); _=int64(first.y)}
type custom int
func (custom) String() string {first.x++;return ""}
func callback(){fmt.Println(custom(0))}
func mutualA(n int){ if n>0{mutualB(n-1)};first.x++ }
func mutualB(n int){ if n>0{mutualA(n-1)};second.y++ }
func add(x []byte){_ = append(x, 1)}
func convert(x []byte){_ = string(x)}
func clone(x,y []byte){copy(x,y)}
func writeGeneric[T any](dst *T, v T){*dst=v}
func withExternal(){ outside.Update(&first.x); second.y++ }
func withUnknown(f func()){ outside.Update(&first.x); f() }
func run(){
 go writeGeneric(&first.x,1)
 go withExternal()
 go withUnknown(nil)
 go viaResult()
 go walk()
 go dates()
 go sorting()
 go relay(&first)
 go cast((*alternate)(&first))
 go bulk(make([]state,1),make([]state,1))
 go relay(&second)
 go stop(&first)
 go clearState(&first)
 go func(){group=container{}}()
 go func(){group.state.x++}()
 go func(){group.extra++}()
 go func(){group.state.y++}()
 go show()
 go callback()
 go mutualA(3)
 go mutualB(2)
 go func(){second.y++}()
 go inner.Set()
 go func(){_ = inner.Value}()
 go outside.Update(&first.x)
 x:=make([]byte,2)
 y:=make([]byte,2)
 go add(x)
 go convert(x)
 go clone(y,x)
 go convert(y)
}
`

func TestProjectIndex(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	put := func(name, src string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}
	put("go.mod", `module sample

go 1.25.0

require (
 inner v0.0.0
 outside v0.0.0
)
replace inner => ./inner
replace outside => ../outside
`)
	put("inner/go.mod", "module inner\n\ngo 1.25.0\n")
	put("inner/data.go", "package inner; var Value int; func Set(){Value++}")
	put("../outside/go.mod", "module outside\n\ngo 1.25.0\n")
	put("../outside/data.go", "package outside; func Update(x *int){*x=1; go func(){}()}")
	put("sample.go", indexedProgram)
	file := filepath.Join(parent, "index.json")
	if err := Analyze(root, file); err != nil {
		t.Fatal(err)
	}
	m, _, err := read(file)
	if err != nil {
		t.Fatal(err)
	}
	site := func(name string) *Summary {
		t.Helper()
		offset := strings.Index(indexedProgram, "go "+name)
		s := m.Sites[m.key(filepath.Join(root, "sample.go"), offset)]
		if offset < 0 || s == nil {
			t.Fatalf("missing site %q", name)
		}
		return s
	}
	for _, test := range []struct{ a, b, want string }{
		{"info()", "relay(&first)", "independent"},
		{"info()", "func(){_=output", "direct"},
		{"auditInfo()", "relay(&first)", "direct"},
		{"configured()", "relay(&first)", "independent"},
		{"logAudit()", "relay(&first)", "direct"},
		{"logAudit()", "relay(&second)", "independent"},
		{"logText()", "relay(&first)", "independent"},
		{"logText()", "func(){_=output", "direct"},
		{"logChanged()", "relay(&first)", "independent"},
		{"l.Print(", "relay(&first)", "independent"},
		{"func(){fmt.Fprintf", "func(){_=output", "direct"},
		{"func(){fmt.Fprint(", "relay(&first)", "independent"},
		{"func(){log.Print", "relay(&first)", "independent"},
		{"func(){_ = strings.Join", "func(){names[", "direct"},
		{"func(){_ = strings.Join", "pass(&one)", "independent"},
		{"pass(&one)", "pass(&two)", "independent"},
		{"pass(&one)", "invoke(update)", "direct"},
		{"pass(&two)", "invoke(update)", "independent"},
		{"invoke(f)", "pass(&two)", "unknown"},
		{"forward(opaque)", "show()", "unknown"},
		{"lock(new", "pass(&one)", "independent"},
		{"l.Lock()", "pass(&two)", "independent"},
		{"func(){*p=1", "pass(&one)", "direct"},
		{"func(){*p=1", "pass(&two)", "independent"},
		{"func(){*q=2", "pass(&one)", "unknown"},
		{"i.run()", "relay(&first)", "direct"},
		{"i.run()", "func(){second.y++", "direct"},
		{"i.run()", "relay(&second)", "independent"},
		{"j.run()", "relay(&second)", "unknown"},
		{"func(){k.run()", "relay(&first)", "direct"},
		{"func(){k.run()", "relay(&second)", "independent"},
		{"f()", "func(){m.y++", "direct"},
		{"f()", "relay(&first)", "independent"},
		{"func(){s.data[", "func(){_ = s.data", "direct"},
		{"func(){*s.ptr", "func(){_ = value", "direct"},
		{"func(){s.buf", "func(){_ = bytes.Count", "direct"},
		{"func(){s.data[", "func(){s.buf", "independent"},
		{"viaResult()", "relay(&first)", "direct"},
		{"viaResult()", "relay(&second)", "independent"},
		{"walk()", "relay(&first)", "direct"},
		{"dates()", "relay(&first)", "independent"},
		{"sorting()", "relay(&first)", "direct"},
		{"sorting()", "relay(&second)", "independent"},
		{"func(){m.stop<-", "func(){m.changed<-", "independent"},
		{"func(){m.stop<-", "func(){m.stop=nil", "direct"},
		{"func(){m.stop<-", "stop(&first)", "direct"},
		{"func(){m.changed<-", "stop(&first)", "independent"},
		{"func(){m.stop<-", "clearState(", "direct"},
		{"func(){m.x++", "func(){m.y++", "independent"},
		{"func(){m.x++", "relay(&first)", "direct"},
		{"relay(&first)", "relay(&second)", "independent"},
		{"relay(&first)", "cast(", "unknown"},
		{"func(){m.x++", "bulk(", "direct"},
		{"relay(&first)", "stop(&first)", "independent"},
		{"func(){group=container", "func(){m.x++", "direct"},
		{"func(){group=container", "func(){group.state.x++", "direct"},
		{"func(){group.state.x++", "func(){group.extra++", "independent"},
		{"func(){group.state.x++", "func(){group.state.y++", "independent"},
		{"func(){group.state.x++", "func(){m.x++", "direct"},
		{"func(){*m.a=", "func(){_ = *m.b", "unknown"},
		{"show()", "relay(&first)", "independent"},
		{"show()", "show()", "independent"},
		{"show()", "func(){m.y++", "direct"},
		{"callback()", "relay(&first)", "independent"},
		{"mutualB(", "relay(&first)", "direct"},
		{"mutualA(", "func(){second.y++", "direct"},
		{"mutualB(", "relay(&second)", "independent"},
		{"inner.Set()", "func(){_ = inner.Value", "direct"},
		{"outside.Update(", "relay(&first)", "independent"},
		{"writeGeneric(", "relay(&first)", "direct"},
		{"withExternal()", "func(){second.y++", "direct"},
		{"withExternal()", "relay(&first)", "independent"},
		{"withUnknown(", "relay(&first)", "unknown"},
		{"add(x)", "convert(x)", "direct"},
		{"add(x)", "convert(y)", "independent"},
		{"clone(", "convert(y)", "direct"},
		{"clone(", "convert(x)", "independent"},
	} {
		a, b := site(test.a), site(test.b)
		if got := Decision(a, b); got != test.want {
			t.Errorf("%s / %s: %s, want %s; %+v %+v", test.a, test.b, got, test.want, a, b)
		}
	}
	if !site("func(){m.stop<-").Reads["field:sample.state.stop"] {
		t.Error("captured receiver lost field identity")
	}
	for key, summary := range m.Sites {
		for reason := range summary.Unknown {
			if strings.HasPrefix(reason, "external:") {
				t.Errorf("%s: unexpected external marker %s", key, reason)
			}
		}
	}
}
