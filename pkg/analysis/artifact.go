package analysis

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const Version = 6

// One manifest per fresh source copy. GIDs are supplied by the AST pass,
// never reconstructed from the SSA traversal order.
type Manifest struct {
	Version                             int
	Root, Build, Original, Instrumented string
	Modules                             []string
	Sites                               map[string]*Summary
	IDs                                 map[uint64]string
	Binaries                            map[string]string
}

type Index struct {
	Digest      string
	Sources     map[uint64]string
	Sites       map[uint64]*Summary
	commonAlloc map[string]string
}

func digest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func buildConfig(root string) (string, error) {
	cmd := exec.Command("go", "env", "-json", "GOVERSION", "GOOS", "GOARCH", "GOFLAGS", "CGO_ENABLED", "GOWORK", "GOTOOLCHAIN", "GOEXPERIMENT")
	cmd.Dir = root
	data, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("SSA build configuration: %w", err)
	}
	return string(data) + "-race -mod=readonly -test ./...", nil
}

// The original snapshot includes module versions. After instrumentation the
// harness adds toolkit and tidies modules, so compare Go sources separately.
func snapshot(root string, original bool) (string, []string, error) {
	h := sha256.New()
	var modules []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "go.mod" {
			modules = append(modules, filepath.Dir(path))
		}
		if !strings.HasSuffix(path, ".go") && !(original && (d.Name() == "go.mod" || d.Name() == "go.sum")) {
			return nil
		}
		sum, err := digest(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%q %s\n", path, sum)
		return nil
	})
	return fmt.Sprintf("%x", h.Sum(nil)), modules, err
}

func (m *Manifest) key(path string, offset int) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	// WalkDir visits enclosing modules before their nested go.mod only
	// when filenames happen to sort that way. Select the longest match.
	module := m.moduleFor(abs)
	if module == "" {
		return ""
	}
	return fmt.Sprintf("%q:%q:%d", module, filepath.ToSlash(abs[len(module)+1:]), offset)
}

// Bind is called serially by the coordinator after successful per-file passes.
func (m *Manifest) Bind(path string, offset int, id uint64) {
	key := m.key(path, offset)
	if previous, exists := m.IDs[id]; exists && previous != key {
		key = ""
	}
	m.IDs[id] = key
}

func (m *Manifest) Save(path string) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

func read(path string) (*Manifest, []byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var m Manifest
	if err = json.Unmarshal(data, &m); err != nil {
		return nil, nil, err
	}
	if m.Version != Version || m.IDs == nil || m.Sites == nil {
		return nil, nil, fmt.Errorf("invalid SSA manifest or version")
	}
	return &m, data, nil
}

func ForStage(path, root string, original bool) (*Manifest, error) {
	m, _, err := read(path)
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	sum, _, err := snapshot(abs, original)
	if err != nil {
		return nil, err
	}
	want := m.Instrumented
	if original {
		want = m.Original
	}
	config, err := buildConfig(abs)
	if err != nil {
		return nil, err
	}
	if m.Root != abs || m.Build != config || sum != want || original != (m.Instrumented == "") || len(m.Binaries) > 0 {
		return nil, fmt.Errorf("SSA stage, source copy or build configuration mismatch")
	}
	return m, nil
}

func (m *Manifest) FinishInstrumentation(path string) error {
	sum, _, err := snapshot(m.Root, false)
	if err != nil {
		return err
	}
	m.Instrumented = sum
	return m.Save(path)
}

func (m *Manifest) AddBinary(bin string) error {
	sum, err := digest(bin)
	if err != nil {
		return err
	}
	if m.Binaries == nil {
		m.Binaries = make(map[string]string)
	}
	m.Binaries[filepath.Base(bin)] = sum
	return nil
}

// Load verifies the exact executable once, before sharing a read-only index
// between sessions of this binary.
func Load(path, bin string) (*Index, error) {
	m, data, err := read(path)
	if err != nil {
		return nil, err
	}
	sum, err := digest(bin)
	if err != nil {
		return nil, err
	}
	if m.Instrumented == "" || m.Binaries[filepath.Base(bin)] != sum {
		return nil, fmt.Errorf("SSA binary mismatch")
	}
	index := &Index{Sources: m.IDs, Digest: fmt.Sprintf("%x", sha256.Sum256(data)), Sites: make(map[uint64]*Summary)}
	for id, key := range m.IDs {
		if key != "" {
			index.Sites[id] = m.Sites[key]
		}
	}
	index.commonAlloc = commonAllocations(index.Sites)
	return index, nil
}
