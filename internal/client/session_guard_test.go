package client

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Quark traffic has one way out: the session transport, which carries
// device.SessionUA. This reads the module's sources and fails on anything
// that could open a second way: a Go default client or transport, an
// http.Client without an explicit Transport, a User-Agent set to anything
// but device.SessionUA, or another browser UA string.
//
// internal/update is the one exception. It talks to the release host, not to
// Quark, with its own updater UA and a plain client.
func TestQuarkTrafficUsesSessionTransport(t *testing.T) {
	root := filepath.Join("..", "..")
	const (
		transportFile = "internal/client/transport.go" // builds the session transport
		uaFile        = "internal/device/device.go"    // defines SessionUA
	)
	fset := token.NewFileSet()
	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		if d.IsDir() {
			if name := d.Name(); rel == "internal/update" || name == "bin" || name == "dist" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		checked++
		fail := func(n ast.Node, msg string) {
			t.Errorf("%s:%d: %s", rel, fset.Position(n.Pos()).Line, msg)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if pkg, ok := n.X.(*ast.Ident); ok && pkg.Name == "http" {
					switch n.Sel.Name {
					case "DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm":
						fail(n, "http."+n.Sel.Name+" bypasses the session transport; use client.NewSessionHTTP")
					case "Transport":
						if rel != transportFile {
							fail(n, "http.Transport outside the session transport; use client.NewBrowserTransport")
						}
					}
				}
			case *ast.CompositeLit:
				if !isSel(n.Type, "http", "Client") {
					break
				}
				hasTransport := false
				for _, el := range n.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Transport" {
							hasTransport = true
						}
					}
				}
				if !hasTransport {
					fail(n, "http.Client without a Transport uses Go's default; use client.NewSessionHTTP")
				}
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok || len(n.Args) != 2 || (sel.Sel.Name != "Set" && sel.Sel.Name != "Add") {
					break
				}
				key, ok := n.Args[0].(*ast.BasicLit)
				if !ok || key.Kind != token.STRING {
					break
				}
				if name, _ := strconv.Unquote(key.Value); !strings.EqualFold(name, "User-Agent") {
					break
				}
				if v, ok := n.Args[1].(*ast.Ident); ok && v.Name == "SessionUA" && rel == uaFile {
					break
				}
				if !isSel(n.Args[1], "device", "SessionUA") {
					fail(n, "User-Agent must be device.SessionUA")
				}
			case *ast.BasicLit:
				if n.Kind != token.STRING || rel == uaFile {
					break
				}
				if s, _ := strconv.Unquote(n.Value); strings.Contains(s, "Mozilla/") || strings.Contains(s, "AppleWebKit/") || strings.Contains(s, "quark-cloud-drive/") {
					fail(n, "a second User-Agent string; device.SessionUA is the only one")
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 20 {
		t.Fatalf("only %d source files read; the module root moved?", checked)
	}
}

func isSel(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == pkg && sel.Sel.Name == name
}
