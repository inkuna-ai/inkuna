package proc

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// startsOutsideProc is the code outside this package that may start a
// process another way, each with the reason. A key is a file and its
// top-level function or variable, or a directory ending in "/". Anything
// else that starts a process fails TestOnlyProcStartsProcesses, so a new
// call goes through Command or Interactive, or is added here with why.
var startsOutsideProc = map[string]string{
	"cmd/inkunactl/diff.go openPage": "opens the page in the person's viewer, which must outlive inkunactl; " +
		"it waits for nothing and releases the process at once",
	"cmd/inkunactl/install_inkuna.go openApp": "starts the installed app, which must outlive inkunactl; " +
		"it takes a process group of its own (Configure), so closing the terminal does not close it",
	"cmd/inkunactl/install.go runAttached": "runs a package manager or sign-in attached to the terminal; " +
		"in a process group of its own it would be a background job, stopped when it reads the terminal, " +
		"and Ctrl-C reaches it with inkunactl",
	"cmd/pathcheck/main.go buildRoots":      "a build tool that asks go for its paths, never part of a running Inkuna",
	"internal/notices/notices.go GoModules": "builds the third-party notices with go list, never part of a running Inkuna",
	"internal/testutil/":                    "test support, built only into tests, which end what they start themselves",
}

// starters is every function that starts a process, by import path.
var starters = map[string]map[string]bool{
	"os/exec": {"Command": true, "CommandContext": true},
	"os":      {"StartProcess": true},
	"syscall": {"ForkExec": true, "StartProcess": true},
}

// TestOnlyProcStartsProcesses fails when code outside this package starts
// a process without it and is not in startsOutsideProc. Such a process
// leads no process group of its own, so a cancel ends it but not what it
// started; it joins no job on Windows; and it carries no mark, so after a
// crash the next Inkuna cannot find it (EndLeftOver). Shutdown does not
// wait for it either.
func TestOnlyProcStartsProcesses(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("find the module root: %v", err)
	}
	found := make(map[string][]string)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if entry.IsDir() {
			if relative == "." {
				return nil
			}
			if strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" || entry.Name() == "testdata" || relative == "internal/proc" {
				return filepath.SkipDir
			}
			// Another module, such as tools/, is not Inkuna.
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(relative, ".go") || strings.HasSuffix(relative, "_test.go") {
			return nil
		}
		for _, start := range processStarts(t, path) {
			key := relative + " " + start.function
			found[key] = append(found[key], start.call)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	used := make(map[string]bool)
	var unlisted []string
	for key, calls := range found {
		if listed, ok := allowed(key); ok {
			used[listed] = true
			continue
		}
		unlisted = append(unlisted, key+": "+strings.Join(calls, ", "))
	}
	sort.Strings(unlisted)
	for _, line := range unlisted {
		t.Errorf("%s starts a process without internal/proc; use proc.Command or proc.Interactive, or add it to startsOutsideProc with the reason", line)
	}
	for key := range startsOutsideProc {
		if !used[key] {
			t.Errorf("startsOutsideProc lists %q, which starts no process now; remove it", key)
		}
	}
}

// allowed finds the startsOutsideProc entry for key: its file and function,
// or a directory that holds the file.
func allowed(key string) (string, bool) {
	if _, ok := startsOutsideProc[key]; ok {
		return key, true
	}
	for listed := range startsOutsideProc {
		if strings.HasSuffix(listed, "/") && strings.HasPrefix(key, listed) {
			return listed, true
		}
	}
	return "", false
}

type processStart struct {
	function string
	call     string
}

// processStarts lists the calls in a file that start a process, and the
// exec.Cmd values it builds by hand, with the top-level function or
// variable each is in.
func processStarts(t *testing.T, path string) []processStart {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	imported := make(map[string]string)
	for _, spec := range file.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		if _, watched := starters[importPath]; !watched {
			continue
		}
		name := importPath[strings.LastIndex(importPath, "/")+1:]
		if spec.Name != nil {
			name = spec.Name.Name
		}
		imported[name] = importPath
	}
	if len(imported) == 0 {
		return nil
	}
	var starts []processStart
	for _, declaration := range file.Decls {
		function := declarationName(declaration)
		ast.Inspect(declaration, func(node ast.Node) bool {
			var selector *ast.SelectorExpr
			switch node := node.(type) {
			case *ast.CallExpr:
				selector, _ = node.Fun.(*ast.SelectorExpr)
				if selector == nil {
					return true
				}
				if importPath, ok := packageOf(selector, imported); !ok || !starters[importPath][selector.Sel.Name] {
					return true
				}
			case *ast.CompositeLit:
				selector, _ = node.Type.(*ast.SelectorExpr)
				if selector == nil {
					return true
				}
				if importPath, ok := packageOf(selector, imported); !ok || importPath != "os/exec" || selector.Sel.Name != "Cmd" {
					return true
				}
			default:
				return true
			}
			starts = append(starts, processStart{function: function, call: selector.X.(*ast.Ident).Name + "." + selector.Sel.Name})
			return true
		})
	}
	return starts
}

func packageOf(selector *ast.SelectorExpr, imported map[string]string) (string, bool) {
	name, ok := selector.X.(*ast.Ident)
	if !ok {
		return "", false
	}
	importPath, ok := imported[name.Name]
	return importPath, ok
}

// declarationName is a top-level function's name, with its receiver's type
// for a method, or the names a variable declaration declares.
func declarationName(declaration ast.Decl) string {
	switch declaration := declaration.(type) {
	case *ast.FuncDecl:
		if declaration.Recv == nil || len(declaration.Recv.List) == 0 {
			return declaration.Name.Name
		}
		receiver := declaration.Recv.List[0].Type
		if star, ok := receiver.(*ast.StarExpr); ok {
			receiver = star.X
		}
		if generic, ok := receiver.(*ast.IndexExpr); ok {
			receiver = generic.X
		}
		if named, ok := receiver.(*ast.Ident); ok {
			return named.Name + "." + declaration.Name.Name
		}
		return declaration.Name.Name
	case *ast.GenDecl:
		var names []string
		for _, spec := range declaration.Specs {
			if value, ok := spec.(*ast.ValueSpec); ok {
				for _, name := range value.Names {
					names = append(names, name.Name)
				}
			}
		}
		return strings.Join(names, ",")
	}
	return ""
}
