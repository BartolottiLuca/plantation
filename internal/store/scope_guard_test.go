package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strings"
	"testing"
)

// SPEC §17's closed list of shared methods, entry for entry. Adding to it is an
// amendment to that section.
var (
	sharedRepos = map[string]bool{
		"SessionRepo": true,
		"UserRepo":    true,
		"WeatherRepo": true,
	}
	sharedMethods = map[string]bool{
		"DraftRepo.Spent":              true,
		"DraftRepo.Start":              true,
		"HouseholdRepo.Create":         true,
		"HouseholdRepo.Get":            true,
		"HouseholdRepo.List":           true,
		"HouseholdTokenRepo.Household": true,
		"NotificationRepo.StaleClaims": true,
		"RetentionRepo.PurgeOlderThan": true,
		"SpeciesRepo.CreateShared":     true,
		"SpeciesRepo.UpdateShared":     true,
	}
)

type repoMethod struct {
	repo, method string
	pos          string
	scoped       bool
}

func (m repoMethod) name() string { return m.repo + "." + m.method }

func (m repoMethod) shared() bool { return sharedRepos[m.repo] || sharedMethods[m.name()] }

// repoMethods parses the package source rather than reflecting over a registry,
// so a repository added later is covered without anyone remembering to list it.
func repoMethods(t *testing.T) []repoMethod {
	t.Helper()
	fset := token.NewFileSet()
	var out []repoMethod
	for _, name := range sourceFiles(t) {
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parsing %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || !fn.Name.IsExported() {
				continue
			}
			repo := receiverName(fn.Recv.List[0].Type)
			if !strings.HasSuffix(repo, "Repo") {
				continue
			}
			params := flattenParams(fn.Type.Params)
			out = append(out, repoMethod{
				repo:   repo,
				method: fn.Name.Name,
				pos:    fset.Position(fn.Pos()).String(),
				scoped: len(params) >= 2 &&
					isSelector(params[0], "context", "Context") &&
					isSelector(params[1], "domain", "HouseholdID"),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name() < out[j].name() })
	return out
}

func sourceFiles(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("reading package dir: %v", err)
	}
	var out []string
	for _, e := range entries {
		if name := e.Name(); strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			out = append(out, name)
		}
	}
	return out
}

func receiverName(expr ast.Expr) string {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func flattenParams(fields *ast.FieldList) []ast.Expr {
	var out []ast.Expr
	for _, f := range fields.List {
		n := len(f.Names)
		if n == 0 {
			n = 1
		}
		for range n {
			out = append(out, f.Type)
		}
	}
	return out
}

func isSelector(expr ast.Expr, pkg, name string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg && sel.Sel.Name == name
}

// scopedRepoMethods is every method the guard holds to a household; the
// isolation test must assert each one.
func scopedRepoMethods(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, m := range repoMethods(t) {
		if !m.shared() {
			out = append(out, m.name())
		}
	}
	return out
}

func TestScopeGuardEveryRepoMethodIsScopedOrShared(t *testing.T) {
	methods := repoMethods(t)
	seen := map[string]bool{}
	for _, m := range methods {
		seen[m.repo] = true
		seen[m.name()] = true
		if m.shared() || m.scoped {
			continue
		}
		t.Errorf("%s (%s) takes no domain.HouseholdID after its context and is not on SPEC §17's shared list",
			m.name(), m.pos)
	}
	if !seen["PlantRepo.Get"] {
		t.Fatalf("parsed %d repository methods and PlantRepo.Get is not among them: the guard is not reading this package", len(methods))
	}
	for name := range sharedRepos {
		if !seen[name] {
			t.Errorf("shared list names %s, which has no methods: keep the list equal to SPEC §17", name)
		}
	}
	for name := range sharedMethods {
		if !seen[name] {
			t.Errorf("shared list names %s, which does not exist: keep the list equal to SPEC §17", name)
		}
	}
}
