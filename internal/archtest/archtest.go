package archtest

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
)

const nativeMain = "main_nativeui.go"

func checkRepository(root string, report func(string)) error {
	var foundMain bool
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path != root {
				switch entry.Name() {
				case ".git", ".ref", "node_modules", "vendor", "third_party", "testdata", "build":
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") || !entry.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		isRoot := !strings.Contains(rel, "/")
		checkMain := isRoot
		checkEvents := strings.HasPrefix(rel, "internal/events/")
		checkHTTP := !strings.HasPrefix(rel, "internal/provider/transport/") && !strings.HasPrefix(rel, "internal/platform/")
		mode := parser.SkipObjectResolution
		if checkHTTP {
			mode = 0 // Resolve local declarations to distinguish HTTP methods from e.g. sync.Once.Do.
		}
		if checkMain {
			mode |= parser.ParseComments
		} else if !checkEvents && !checkHTTP {
			mode |= parser.ImportsOnly
		}
		positions := token.NewFileSet()
		file, err := parser.ParseFile(positions, path, nil, mode)
		if err != nil {
			report(fmt.Sprintf("%s: %v", rel, err))
			return nil
		}
		fail := func(pos token.Pos, hit, rule string) {
			report(fmt.Sprintf("%s:%d: %s: %s", rel, positions.Position(pos).Line, hit, rule))
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				fail(spec.Pos(), spec.Path.Value, "invalid import path")
				continue
			}
			if rule := importViolation(rel, isRoot && file.Name.Name == "main", imported); rule != "" {
				fail(spec.Pos(), spec.Path.Value, rule)
			}
		}
		if checkHTTP {
			checkHTTPCalls(file, fail)
		}
		if checkEvents {
			for _, decl := range file.Decls {
				types, ok := decl.(*ast.GenDecl)
				if !ok || types.Tok != token.TYPE {
					continue
				}
				for _, spec := range types.Specs {
					typ := spec.(*ast.TypeSpec)
					checkPayloadType(typ.Type, func(pos token.Pos, hit string) {
						fail(pos, hit, typ.Name.Name+" must use typed payload fields")
					})
				}
			}
		}
		if checkMain {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv != nil || fn.Name.Name != "main" {
					continue
				}
				if rel != nativeMain {
					fail(fn.Pos(), "func main", "entrypoint belongs in "+nativeMain)
					continue
				}
				if foundMain {
					fail(fn.Pos(), "func main", "duplicate entrypoint")
					continue
				}
				foundMain = true
				if file.Name.Name != "main" || fn.Type.TypeParams != nil || len(fn.Type.Params.List) != 0 || fn.Type.Results != nil || fn.Body == nil {
					fail(fn.Pos(), "func main", "entrypoint must define func main() in package main")
				}
				checkNoNativeUITag(file, fail)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !foundMain {
		report(nativeMain + ":1: expected func main()")
	}
	return nil
}

func importViolation(file string, rootMain bool, imported string) string {
	in := func(dir string) bool { return strings.HasPrefix(file, dir+"/") }
	pkg := func(path string) bool { return imported == path || strings.HasPrefix(imported, path+"/") }
	switch {
	case pkg("github.com/egoist/mygo") && !rootMain && !in("adapters") && !in("internal/platform") && !in("scripts") && !in("cmd"):
		return "mygo imports are restricted to adapters, internal/platform, scripts, cmd and root package main"
	case pkg("tangbao/adapters/webview"):
		return "webview adapter is retired"
	case pkg("tangbao/internal/legacychat"):
		return "legacychat is retired"
	case in("internal/tools") && (pkg("tangbao/internal/tangma") || pkg("tangbao/internal/acphost")):
		return "tools must not depend on runtime packages"
	}
	return ""
}

// checkHTTPCalls recognizes package calls and methods with local HTTP type
// evidence, without loading package dependencies or flagging sync.Once.Do.
func checkHTTPCalls(file *ast.File, fail func(token.Pos, string, string)) {
	var httpName, platformName string
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		name := filepath.Base(path)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		switch path {
		case "net/http":
			httpName = name
		case "tangbao/internal/platform":
			platformName = name
		}
	}
	var origin func(ast.Expr, map[*ast.Object]bool) string
	origin = func(expr ast.Expr, seen map[*ast.Object]bool) string {
		if name := importMember(expr, httpName); name != "" {
			return name
		}
		switch expr := ast.Unparen(expr).(type) {
		case *ast.UnaryExpr:
			if expr.Op == token.AND {
				return origin(expr.X, seen)
			}
		case *ast.StarExpr:
			return origin(expr.X, seen)
		case *ast.CompositeLit:
			return origin(expr.Type, seen)
		case *ast.CallExpr:
			if importMember(expr.Fun, platformName) == "ProviderTransport" {
				return "RoundTripper"
			}
			return origin(expr.Fun, seen)
		case *ast.Ident:
			if expr.Obj == nil || seen[expr.Obj] {
				return ""
			}
			seen[expr.Obj] = true
			switch decl := expr.Obj.Decl.(type) {
			case *ast.Field:
				return origin(decl.Type, seen)
			case *ast.TypeSpec:
				if decl.Assign.IsValid() {
					return origin(decl.Type, seen)
				}
			case *ast.ValueSpec:
				if decl.Type != nil {
					return origin(decl.Type, seen)
				}
				for i, id := range decl.Names {
					if id.Obj == expr.Obj && i < len(decl.Values) {
						return origin(decl.Values[i], seen)
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range decl.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && id.Obj == expr.Obj && i < len(decl.Rhs) {
						return origin(decl.Rhs[i], seen)
					}
				}
			case *ast.FuncDecl:
				return origin(decl.Type, seen)
			}
		case *ast.FuncType:
			if results := expr.Results; results != nil && len(results.List) == 1 {
				return origin(results.List[0].Type, seen)
			}
		}
		return ""
	}
	const rule = "HTTP requests belong in internal/provider/transport or internal/platform"
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch name := importMember(call.Fun, httpName); name {
		case "NewRequest", "NewRequestWithContext", "Get", "Head", "Post", "PostForm":
			fail(call.Pos(), "net/http."+name+"()", rule)
			return true
		}
		if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
			switch sel.Sel.Name {
			case "Do", "RoundTrip", "Get", "Head", "Post", "PostForm":
				switch receiver := origin(sel.X, make(map[*ast.Object]bool)); receiver {
				case "Client", "DefaultClient", "Transport", "RoundTripper", "DefaultTransport":
					fail(call.Pos(), "net/http."+receiver+"."+sel.Sel.Name+"()", rule)
				default:
					if (sel.Sel.Name == "Do" || sel.Sel.Name == "RoundTrip") && len(call.Args) > 0 {
						arg := origin(call.Args[len(call.Args)-1], make(map[*ast.Object]bool))
						if arg == "Request" || arg == "NewRequest" || arg == "NewRequestWithContext" {
							fail(call.Pos(), "."+sel.Sel.Name+"() with net/http request", rule)
						}
					}
				}
			}
		}
		return true
	})
}

func importMember(expr ast.Expr, pkg string) string {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.SelectorExpr:
		if id, ok := ast.Unparen(expr.X).(*ast.Ident); ok && id.Obj == nil && id.Name == pkg {
			return expr.Sel.Name
		}
	case *ast.Ident:
		if pkg == "." && expr.Obj == nil {
			return expr.Name
		}
	}
	return ""
}

func checkPayloadType(expr ast.Expr, fail func(token.Pos, string)) {
	fields := func(list *ast.FieldList) {
		if list != nil {
			for _, field := range list.List {
				checkPayloadType(field.Type, fail)
			}
		}
	}
	switch node := expr.(type) {
	case *ast.Ident:
		if node.Name == "any" {
			fail(node.Pos(), "any")
		}
	case *ast.InterfaceType:
		if len(node.Methods.List) == 0 {
			fail(node.Pos(), "interface{}")
		}
	case *ast.StructType:
		fields(node.Fields)
	case *ast.MapType:
		checkPayloadType(node.Key, fail)
		checkPayloadType(node.Value, fail)
	case *ast.ArrayType:
		checkPayloadType(node.Elt, fail)
	case *ast.StarExpr:
		checkPayloadType(node.X, fail)
	case *ast.ChanType:
		checkPayloadType(node.Value, fail)
	case *ast.ParenExpr:
		checkPayloadType(node.X, fail)
	case *ast.IndexExpr:
		checkPayloadType(node.Index, fail)
	case *ast.IndexListExpr:
		for _, arg := range node.Indices {
			checkPayloadType(arg, fail)
		}
	case *ast.FuncType:
		fields(node.Params)
		fields(node.Results)
	case *ast.Ellipsis:
		checkPayloadType(node.Elt, fail)
	}
}

func checkNoNativeUITag(file *ast.File, fail func(token.Pos, string, string)) {
	for _, group := range file.Comments {
		if group.Pos() > file.Package {
			break
		}
		for _, comment := range group.List {
			if !constraint.IsGoBuild(comment.Text) {
				continue
			}
			expr, err := constraint.Parse(comment.Text)
			if err == nil && strings.Contains(expr.String(), "nativeui") {
				fail(comment.Pos(), comment.Text, "retired nativeui build tag")
			}
		}
	}
}
