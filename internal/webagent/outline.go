package webagent

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// OutlineSymbol describes a single top-level or member symbol extracted from source code.
type OutlineSymbol struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// FileOutline summarizes symbols inside one workspace file.
type FileOutline struct {
	Path      string          `json:"path"`
	Language  string          `json:"language"`
	LineCount int             `json:"line_count"`
	Symbols   []OutlineSymbol `json:"symbols"`
	Truncated bool            `json:"truncated,omitempty"`
	Error     string          `json:"error,omitempty"`
}

var (
	tsSymRe = regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:abstract\s+)?(?:async\s+)?(function|class|interface|type|enum|const|let|var)\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	tsMethodRe = regexp.MustCompile(`^\s{2,4}(?:public|private|protected|readonly|static|async|override|\s)*(?:get\s+|set\s+)?([A-Za-z_$][A-Za-z0-9_$]*)\s*(?:<[^>]*>)?\s*\([^)]*\)\s*(?::\s*[^\{=]+)?\s*\{`)
	rsSymRe = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:unsafe\s+)?(?:async\s+)?(?:const\s+)?(fn|struct|enum|trait|impl(?:<[^>]*>)?|mod|type|macro_rules!)\s+([A-Za-z_][A-Za-z0-9_:<>,\s]*)`)
	pySymRe = regexp.MustCompile(`^(\s*)(?:async\s+)?(def|class)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	jvmSymRe = regexp.MustCompile(`^\s*(?:public|private|protected|internal|open|final|abstract|static|suspend|override|data|sealed|\s)*(class|interface|enum|object|record|struct|protocol|actor|func|fun)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	mdHeadRe = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*$`)
	yamlKeyRe = regexp.MustCompile(`^([A-Za-z0-9_.-]+):\s*(.*)$`)
	cFuncRe   = regexp.MustCompile(`^(?:static\s+|inline\s+|extern\s+|virtual\s+|constexpr\s+)*(?:struct|class|enum|namespace|template|void|int|bool|char|float|double|auto|size_t|uint\d+_t|int\d+_t|[A-Za-z_][A-Za-z0-9_:<>]*)\s+[\*&]*([A-Za-z_][A-Za-z0-9_:~]*)\s*(?:\([^;]*\)|\{|:)`)
)

// ExtractOutline extracts structural symbols and line ranges for a source file in pure Go.
func ExtractOutline(absPath, relPath string, maxSymbols int) FileOutline {
	if maxSymbols <= 0 {
		maxSymbols = 120
	}
	ext := strings.ToLower(filepath.Ext(absPath))
	lang := detectLanguage(ext)
	out := FileOutline{
		Path:     relPath,
		Language: lang,
	}

	raw, err := os.ReadFile(absPath)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	if isLikelyBinary(raw) {
		out.Error = "binary file skipped"
		return out
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	out.LineCount = len(lines)

	var syms []OutlineSymbol
	switch lang {
	case "go":
		syms = outlineGo(absPath, raw)
	case "typescript", "javascript":
		syms = outlineTSJS(lines)
	case "rust":
		syms = outlineRust(lines)
	case "python":
		syms = outlinePython(lines)
	case "java", "kotlin", "swift":
		syms = outlineJVMOrSwift(lines)
	case "markdown":
		syms = outlineMarkdown(lines)
	case "yaml":
		syms = outlineYAML(lines)
	case "c", "cpp":
		syms = outlineCCPP(lines)
	default:
		syms = outlineGeneric(lines)
	}

	if len(syms) > maxSymbols {
		out.Symbols = syms[:maxSymbols]
		out.Truncated = true
	} else {
		out.Symbols = syms
	}
	return out
}

func detectLanguage(ext string) string {
	switch ext {
	case ".go":
		return "go"
	case ".ts", ".tsx", ".mts", ".cts":
		return "typescript"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	case ".rs":
		return "rust"
	case ".py", ".pyi":
		return "python"
	case ".java":
		return "java"
	case ".kt", ".kts":
		return "kotlin"
	case ".swift":
		return "swift"
	case ".c", ".h":
		return "c"
	case ".cc", ".cpp", ".cxx", ".hpp", ".hh":
		return "cpp"
	case ".md", ".mdx":
		return "markdown"
	case ".yaml", ".yml":
		return "yaml"
	case ".json":
		return "json"
	default:
		return strings.TrimPrefix(ext, ".")
	}
}

func outlineGo(filename string, src []byte) []OutlineSymbol {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, parser.SkipObjectResolution)
	if err != nil && file == nil {
		return outlineGeneric(strings.Split(string(src), "\n"))
	}
	var syms []OutlineSymbol
	if file.Name != nil {
		syms = append(syms, OutlineSymbol{
			Kind:      "package",
			Name:      file.Name.Name,
			StartLine: fset.Position(file.Package).Line,
		})
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			kind := "func"
			name := d.Name.Name
			detail := ""
			if d.Recv != nil && len(d.Recv.List) > 0 {
				kind = "method"
				detail = exprShortString(d.Recv.List[0].Type)
				if detail != "" {
					name = detail + "." + name
				}
			}
			syms = append(syms, OutlineSymbol{
				Kind:      kind,
				Name:      name,
				StartLine: fset.Position(d.Pos()).Line,
				EndLine:   fset.Position(d.End()).Line,
			})
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					kind := "type"
					switch s.Type.(type) {
					case *ast.StructType:
						kind = "struct"
					case *ast.InterfaceType:
						kind = "interface"
					}
					syms = append(syms, OutlineSymbol{
						Kind:      kind,
						Name:      s.Name.Name,
						StartLine: fset.Position(s.Pos()).Line,
						EndLine:   fset.Position(s.End()).Line,
					})
				case *ast.ValueSpec:
					if d.Tok == token.CONST || d.Tok == token.VAR {
						if len(s.Names) > 0 && s.Names[0].IsExported() {
							syms = append(syms, OutlineSymbol{
								Kind:      strings.ToLower(d.Tok.String()),
								Name:      s.Names[0].Name,
								StartLine: fset.Position(s.Pos()).Line,
								EndLine:   fset.Position(s.End()).Line,
							})
						}
					}
				}
			}
		}
	}
	return syms
}

func exprShortString(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return "*" + exprShortString(t.X)
	case *ast.IndexExpr:
		return exprShortString(t.X)
	case *ast.IndexListExpr:
		return exprShortString(t.X)
	default:
		return ""
	}
}

func outlineTSJS(lines []string) []OutlineSymbol {
	var syms []OutlineSymbol
	for i, line := range lines {
		if m := tsSymRe.FindStringSubmatch(line); m != nil {
			kind, name := m[1], m[2]
			// For const/let/var, only include top-level or arrow-function / component declarations.
			if (kind == "const" || kind == "let" || kind == "var") && strings.HasPrefix(line, "  ") {
				continue
			}
			syms = append(syms, OutlineSymbol{
				Kind:      kind,
				Name:      name,
				StartLine: i + 1,
				EndLine:   findBraceEndLine(lines, i),
			})
			continue
		}
		if m := tsMethodRe.FindStringSubmatch(line); m != nil {
			name := m[1]
			if name == "if" || name == "for" || name == "while" || name == "switch" || name == "catch" {
				continue
			}
			syms = append(syms, OutlineSymbol{
				Kind:      "method",
				Name:      name,
				StartLine: i + 1,
				EndLine:   findBraceEndLine(lines, i),
			})
		}
	}
	return syms
}

func outlineRust(lines []string) []OutlineSymbol {
	var syms []OutlineSymbol
	for i, line := range lines {
		if m := rsSymRe.FindStringSubmatch(line); m != nil {
			kind := strings.TrimSpace(m[1])
			if strings.HasPrefix(kind, "impl") {
				kind = "impl"
			}
			name := strings.TrimSpace(strings.Split(strings.Split(m[2], "{")[0], "(")[0])
			name = strings.TrimSuffix(name, ";")
			if len(name) > 64 {
				name = name[:64]
			}
			syms = append(syms, OutlineSymbol{
				Kind:      kind,
				Name:      name,
				StartLine: i + 1,
				EndLine:   findBraceEndLine(lines, i),
			})
		}
	}
	return syms
}

func outlinePython(lines []string) []OutlineSymbol {
	var syms []OutlineSymbol
	for i, line := range lines {
		if m := pySymRe.FindStringSubmatch(line); m != nil {
			indent := len(m[1])
			kind := m[2]
			if kind == "def" && indent > 0 {
				kind = "method"
			}
			endLine := i + 1
			for j := i + 1; j < len(lines); j++ {
				trimmed := strings.TrimSpace(lines[j])
				if trimmed == "" || strings.HasPrefix(trimmed, "#") {
					continue
				}
				curIndent := len(lines[j]) - len(strings.TrimLeft(lines[j], " \t"))
				if curIndent <= indent {
					break
				}
				endLine = j + 1
			}
			syms = append(syms, OutlineSymbol{
				Kind:      kind,
				Name:      m[3],
				StartLine: i + 1,
				EndLine:   endLine,
			})
		}
	}
	return syms
}

func outlineJVMOrSwift(lines []string) []OutlineSymbol {
	var syms []OutlineSymbol
	for i, line := range lines {
		if m := jvmSymRe.FindStringSubmatch(line); m != nil {
			syms = append(syms, OutlineSymbol{
				Kind:      m[1],
				Name:      m[2],
				StartLine: i + 1,
				EndLine:   findBraceEndLine(lines, i),
			})
		}
	}
	return syms
}

func outlineMarkdown(lines []string) []OutlineSymbol {
	var syms []OutlineSymbol
	inFence := false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if m := mdHeadRe.FindStringSubmatch(line); m != nil {
			syms = append(syms, OutlineSymbol{
				Kind:      fmt.Sprintf("h%d", len(m[1])),
				Name:      m[2],
				StartLine: i + 1,
			})
		}
	}
	return syms
}

func outlineYAML(lines []string) []OutlineSymbol {
	var syms []OutlineSymbol
	for i, line := range lines {
		if m := yamlKeyRe.FindStringSubmatch(line); m != nil {
			syms = append(syms, OutlineSymbol{
				Kind:      "key",
				Name:      m[1],
				StartLine: i + 1,
			})
		}
	}
	return syms
}

func outlineCCPP(lines []string) []OutlineSymbol {
	var syms []OutlineSymbol
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if m := cFuncRe.FindStringSubmatch(line); m != nil {
			name := m[1]
			if name == "if" || name == "for" || name == "while" || name == "switch" || name == "return" {
				continue
			}
			syms = append(syms, OutlineSymbol{
				Kind:      "symbol",
				Name:      name,
				StartLine: i + 1,
				EndLine:   findBraceEndLine(lines, i),
			})
		}
	}
	return syms
}

func outlineGeneric(lines []string) []OutlineSymbol {
	var syms []OutlineSymbol
	for i, line := range lines {
		if m := tsSymRe.FindStringSubmatch(line); m != nil {
			syms = append(syms, OutlineSymbol{Kind: m[1], Name: m[2], StartLine: i + 1})
		} else if m := pySymRe.FindStringSubmatch(line); m != nil {
			syms = append(syms, OutlineSymbol{Kind: m[2], Name: m[3], StartLine: i + 1})
		}
	}
	return syms
}

func findBraceEndLine(lines []string, startIdx int) int {
	depth := 0
	seenOpen := false
	limit := startIdx + 400
	if limit > len(lines) {
		limit = len(lines)
	}
	for i := startIdx; i < limit; i++ {
		line := lines[i]
		for j := 0; j < len(line); j++ {
			switch line[j] {
			case '{':
				depth++
				seenOpen = true
			case '}':
				if seenOpen {
					depth--
					if depth == 0 {
						return i + 1
					}
				}
			}
		}
		if !seenOpen && strings.HasSuffix(strings.TrimSpace(line), ";") {
			return i + 1
		}
	}
	return startIdx + 1
}
