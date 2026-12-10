// Package coding defines the bounded monthly-ledger regression used in the
// first coding trial. The test runner never executes arbitrary project code.
package coding

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	Path       = "ledger/range.go"
	Operation  = "repair_month_filter"
	OutputPath = "bean-deliveries/run-{run_id}/ledger/range.go"
	Goal       = "修复账本月度筛选 InMonth。包含当月第一天，不包含下月第一天。空区间和倒序区间均返回 false。只修改该函数的返回表达式，保留其余源码，运行获准的 Go 回归测试。"
)

//go:embed testdata/range.go
var Baseline []byte

//go:embed testdata/range_test.go
var Tests []byte

func SuiteHash() string { h := sha256.Sum256(Tests); return hex.EncodeToString(h[:]) }

type Result struct {
	Exit   int    `json:"exit"`
	Output string `json:"output"`
}
type Checks struct {
	Before Result `json:"before"`
	After  Result `json:"after"`
	Suite  string `json:"suite_sha256"`
}

func expression(src []byte) (int, int, bool) {
	if len(src) > 8192 {
		return 0, 0, false
	}
	fset := token.NewFileSet()
	f, e := parser.ParseFile(fset, "range.go", src, parser.ParseComments)
	if e != nil || f.Name.Name != "ledger" || len(f.Decls) != 1 {
		return 0, 0, false
	}
	fn, ok := f.Decls[0].(*ast.FuncDecl)
	if !ok || fn.Name.Name != "InMonth" || fn.Body == nil || len(fn.Body.List) != 1 {
		return 0, 0, false
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return 0, 0, false
	}
	x := ret.Results[0]
	a, b := fset.PositionFor(x.Pos(), false).Offset, fset.PositionFor(x.End(), false).Offset
	if !pure(x) || bytes.Contains(src[a:b], []byte("//")) || bytes.Contains(src[a:b], []byte("/*")) {
		return 0, 0, false
	}
	return a, b, true
}
func pure(x ast.Expr) bool {
	switch n := x.(type) {
	case *ast.Ident:
		return n.Name == "day" || n.Name == "start" || n.Name == "next" || n.Name == "true" || n.Name == "false"
	case *ast.ParenExpr:
		return pure(n.X)
	case *ast.UnaryExpr:
		return n.Op == token.NOT && pure(n.X)
	case *ast.BinaryExpr:
		switch n.Op {
		case token.LEQ, token.GEQ, token.LSS, token.GTR, token.EQL, token.NEQ, token.LAND, token.LOR:
			return pure(n.X) && pure(n.Y)
		}
	}
	return false
}

// Admit multiple repairs but keep every byte outside the expression unchanged.
func Safe(candidate []byte) bool {
	a, b, ok := expression(Baseline)
	c, d, valid := expression(candidate)
	return ok && valid && bytes.Equal(Baseline[:a], candidate[:c]) && bytes.Equal(Baseline[b:], candidate[d:])
}
func Test(ctx context.Context, src []byte) (Result, error) {
	if !Safe(src) {
		return Result{}, errors.New("source_outside_approved_change")
	}
	g := os.Getenv("BEAN_GO")
	if g == "" {
		var e error
		g, e = exec.LookPath("go")
		if e != nil {
			return Result{}, errors.New("go_toolchain_unavailable")
		}
	}
	if !filepath.IsAbs(g) {
		return Result{}, errors.New("go_toolchain_must_be_absolute")
	}
	wd, e := os.MkdirTemp("", "bean-go-test-")
	if e != nil {
		return Result{}, e
	}
	defer os.RemoveAll(wd)
	for name, b := range map[string][]byte{"go.mod": []byte("module example.invalid/bean/ledger\n\ngo 1.25.0\n"), "range.go": src, "range_test.go": Tests} {
		if e = os.WriteFile(filepath.Join(wd, name), b, 0600); e != nil {
			return Result{}, e
		}
	}
	cache := os.Getenv("BEAN_GO_CACHE")
	if cache == "" {
		root, e := os.UserCacheDir()
		if e != nil {
			return Result{}, e
		}
		cache = filepath.Join(root, "go-build")
	}
	c, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, g, "test", "-v", "-count=1", "-timeout=5s", ".")
	cmd.Dir = wd
	cmd.Env = []string{"PATH=" + filepath.Dir(g), "HOME=" + wd, "GOCACHE=" + cache, "GOWORK=off", "GOENV=off", "GOFLAGS=", "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "CGO_ENABLED=0"}
	out, err := cmd.CombinedOutput()
	if c.Err() != nil {
		return Result{}, c.Err()
	}
	if len(out) > 32768 {
		return Result{}, errors.New("unexpected_test_output")
	}
	output := string(out)
	if err == nil && strings.Contains(output, "--- PASS: TestInMonth") && strings.Contains(output, "--- PASS: TestRangeProperties") {
		return Result{0, output}, nil
	}
	var ex *exec.ExitError
	if errors.As(err, &ex) && ex.ExitCode() == 1 && strings.Contains(output, "--- FAIL: TestInMonth") {
		return Result{1, output}, nil
	}
	return Result{}, errors.New("go_test_did_not_run_the_approved_suite")
}
