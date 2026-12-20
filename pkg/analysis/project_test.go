package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const indexedProgram = `package sample
import ("context"; "fmt"; "time"; "inner"; "outside")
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
func run(){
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
		{"callback()", "relay(&first)", "unknown"},
		{"mutualB(", "relay(&first)", "direct"},
		{"mutualA(", "func(){second.y++", "direct"},
		{"mutualB(", "relay(&second)", "independent"},
		{"inner.Set()", "func(){_ = inner.Value", "direct"},
		{"outside.Update(", "relay(&first)", "unknown"},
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
	if !site("outside.Update(").Unknown["external:outside.Update"] {
		t.Error("followed dependency body")
	}
}
