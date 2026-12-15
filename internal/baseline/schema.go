package baseline

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/inkuna-ai/inkuna/internal/domain"
)

// EventSchema says which run event schema the baseline was recorded
// against: domain.RunEvent's contract version, its kinds, the payload keys
// Inkuna's own events set, and the checksum of the JSON Schema written
// beside baseline.json.
type EventSchema struct {
	ContractVersion int          `json:"contractVersion"`
	Kinds           []string     `json:"kinds"`
	PayloadKeys     []PayloadKey `json:"payloadKeys"`
	File            string       `json:"file"`
	SHA256          string       `json:"sha256"`
}

// PayloadKey is a payload key Inkuna's own code sets on an event, and the
// package that sets it.
type PayloadKey struct {
	Key     string `json:"key"`
	Package string `json:"package"`
}

// GenerateEventSchema derives a JSON Schema (draft 2020-12) for
// domain.RunEvent from the type itself, with the field docs, the kinds,
// and the payload keys read from the Go source under root. The schema is
// what the events table's event_json holds.
func GenerateEventSchema(root string) ([]byte, EventSchema, error) {
	docs, err := domainDocs(filepath.Join(root, "internal", "domain"))
	if err != nil {
		return nil, EventSchema{}, err
	}
	kinds, err := eventKinds(filepath.Join(root, "internal", "domain"))
	if err != nil {
		return nil, EventSchema{}, err
	}
	keys, err := payloadKeys(root)
	if err != nil {
		return nil, EventSchema{}, err
	}
	builder := schemaBuilder{docs: docs, kinds: kinds, keys: keys, defs: map[string]any{}}
	event := reflect.TypeFor[domain.RunEvent]()
	schema := builder.object(event)
	schema["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	schema["title"] = "RunEvent"
	schema["description"] = fmt.Sprintf("One event on a step run's timeline, as the events table stores it in event_json. Contract version %d. Derived from domain.RunEvent by task baseline; see docs/baseline.md.", domain.ContractVersion)
	schema["$defs"] = builder.defs
	var data bytes.Buffer
	encoder := json.NewEncoder(&data)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(schema); err != nil {
		return nil, EventSchema{}, fmt.Errorf("encode the run event schema: %w", err)
	}
	sum := sha256.Sum256(data.Bytes())
	names := make([]string, len(kinds))
	for index, kind := range kinds {
		names[index] = string(kind)
	}
	return data.Bytes(), EventSchema{
		ContractVersion: domain.ContractVersion, Kinds: names, PayloadKeys: keys,
		File: SchemaFile, SHA256: hex.EncodeToString(sum[:]),
	}, nil
}

type schemaBuilder struct {
	// docs are the domain package's doc comments, by "Type" and
	// "Type.Field".
	docs  map[string]string
	kinds []domain.EventKind
	keys  []PayloadKey
	defs  map[string]any
}

var (
	timeType = reflect.TypeFor[time.Time]()
	kindType = reflect.TypeFor[domain.EventKind]()
)

// schemaFor is the schema of one Go type as encoding/json writes it.
func (builder *schemaBuilder) schemaFor(value reflect.Type) map[string]any {
	switch value {
	case timeType:
		return map[string]any{"type": "string", "format": "date-time"}
	case kindType:
		kinds := make([]string, len(builder.kinds))
		for index, kind := range builder.kinds {
			kinds[index] = string(kind)
		}
		return map[string]any{"type": "string", "enum": kinds}
	}
	switch value.Kind() {
	case reflect.Pointer:
		return builder.schemaFor(value.Elem())
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Slice, reflect.Array:
		return map[string]any{"type": "array", "items": builder.schemaFor(value.Elem())}
	case reflect.Map:
		if value.Elem().Kind() == reflect.Interface {
			return map[string]any{"type": "object"}
		}
		return map[string]any{"type": "object", "additionalProperties": builder.schemaFor(value.Elem())}
	case reflect.Struct:
		// Named structs are shared definitions, so a type used twice is
		// described once.
		if value.Name() != "" {
			if _, done := builder.defs[value.Name()]; !done {
				builder.defs[value.Name()] = map[string]any{}
				builder.defs[value.Name()] = builder.object(value)
			}
			return map[string]any{"$ref": "#/$defs/" + value.Name()}
		}
		return builder.object(value)
	}
	// Interfaces and anything else hold whatever JSON was written.
	return map[string]any{}
}

// object is a struct's schema: each exported field under its JSON name,
// required unless it is omitted when empty.
func (builder *schemaBuilder) object(value reflect.Type) map[string]any {
	properties := map[string]any{}
	required := []string{}
	var add func(value reflect.Type)
	add = func(value reflect.Type) {
		for index := range value.NumField() {
			field := value.Field(index)
			tag := field.Tag.Get("json")
			if !field.IsExported() || tag == "-" {
				continue
			}
			name, options, _ := strings.Cut(tag, ",")
			// An embedded struct without a name of its own puts its fields
			// in the parent, as encoding/json does.
			if field.Anonymous && name == "" && field.Type.Kind() == reflect.Struct {
				add(field.Type)
				continue
			}
			if name == "" {
				name = field.Name
			}
			schema := builder.schemaFor(field.Type)
			if doc := builder.docs[value.Name()+"."+field.Name]; doc != "" {
				schema = withDescription(schema, doc)
			}
			if value == reflect.TypeFor[domain.RunEvent]() && field.Name == "Payload" {
				schema = withDescription(schema, builder.payloadDescription())
			}
			properties[name] = schema
			if !slices.Contains(strings.Split(options, ","), "omitempty") {
				required = append(required, name)
			}
		}
	}
	add(value)
	schema := map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	if doc := builder.docs[value.Name()]; doc != "" {
		schema["description"] = doc
	}
	return schema
}

func (builder *schemaBuilder) payloadDescription() string {
	keys := make([]string, len(builder.keys))
	for index, key := range builder.keys {
		keys[index] = key.Key + " (" + key.Package + ")"
	}
	return "For an event normalized from a provider CLI's stream, the CLI's own event, sanitized, so its keys are that CLI version's. Inkuna's own events set: " + strings.Join(keys, ", ") + "."
}

// withDescription adds a description beside a $ref without changing the
// shared definition.
func withDescription(schema map[string]any, description string) map[string]any {
	copied := make(map[string]any, len(schema)+1)
	for key, value := range schema {
		copied[key] = value
	}
	if existing, ok := copied["description"].(string); ok && existing != "" {
		description = existing + " " + description
	}
	copied["description"] = description
	return copied
}

// domainDocs reads the doc comments of the domain package's types and
// struct fields.
func domainDocs(directory string) (map[string]string, error) {
	files, err := parseDirectory(directory, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	docs := map[string]string{}
	text := func(groups ...*ast.CommentGroup) string {
		for _, group := range groups {
			if group != nil {
				return strings.Join(strings.Fields(group.Text()), " ")
			}
		}
		return ""
	}
	for _, file := range files {
		for _, declaration := range file.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.TYPE {
				continue
			}
			for _, spec := range general.Specs {
				typeSpec := spec.(*ast.TypeSpec)
				if doc := text(typeSpec.Doc, general.Doc); doc != "" {
					docs[typeSpec.Name.Name] = doc
				}
				structType, ok := typeSpec.Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, field := range structType.Fields.List {
					doc := text(field.Doc, field.Comment)
					for _, name := range field.Names {
						if doc != "" {
							docs[typeSpec.Name.Name+"."+name.Name] = doc
						}
					}
				}
			}
		}
	}
	return docs, nil
}

// eventKinds are the EventKind constants the domain package declares, in
// declaration order.
func eventKinds(directory string) ([]domain.EventKind, error) {
	files, err := parseDirectory(directory, 0)
	if err != nil {
		return nil, err
	}
	var kinds []domain.EventKind
	for _, file := range files {
		for _, declaration := range file.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.CONST {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				if ident, ok := value.Type.(*ast.Ident); !ok || ident.Name != "EventKind" {
					continue
				}
				for _, expression := range value.Values {
					literal, ok := expression.(*ast.BasicLit)
					if !ok || literal.Kind != token.STRING {
						return nil, fmt.Errorf("an EventKind constant is not a string literal")
					}
					kind, err := strconv.Unquote(literal.Value)
					if err != nil {
						return nil, err
					}
					kinds = append(kinds, domain.EventKind(kind))
				}
			}
		}
	}
	if len(kinds) == 0 {
		return nil, fmt.Errorf("found no EventKind constants in %s", directory)
	}
	return kinds, nil
}

// payloadKeys finds the keys Inkuna's own code puts in an event's payload:
// a map literal set as a Payload field or passed as the payload of the
// runtime's event helper, in the non-test Go files under internal/, test
// support aside.
func payloadKeys(root string) ([]PayloadKey, error) {
	found := map[PayloadKey]bool{}
	internal := filepath.Join(root, "internal")
	err := filepath.WalkDir(internal, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			// Test data and test support, such as internal/testutil and a
			// contract suite named as Go names one (eventlogtest), build
			// events no running Inkuna stores.
			if name := entry.Name(); name == "testdata" || name == "testutil" || strings.HasSuffix(name, "test") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		relative, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(relative)
		collect := func(expression ast.Expr) {
			literal, ok := expression.(*ast.CompositeLit)
			if !ok {
				return
			}
			for _, element := range literal.Elts {
				pair, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if key, ok := pair.Key.(*ast.BasicLit); ok && key.Kind == token.STRING {
					if name, err := strconv.Unquote(key.Value); err == nil {
						found[PayloadKey{Key: name, Package: pkg}] = true
					}
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.AssignStmt:
				for index, target := range node.Lhs {
					if selector, ok := target.(*ast.SelectorExpr); ok && selector.Sel.Name == "Payload" && index < len(node.Rhs) {
						collect(node.Rhs[index])
					}
				}
			case *ast.KeyValueExpr:
				if ident, ok := node.Key.(*ast.Ident); ok && ident.Name == "Payload" {
					collect(node.Value)
				}
			case *ast.CallExpr:
				// The runtime's event(runID, sequence, kind, summary, payload).
				if ident, ok := node.Fun.(*ast.Ident); ok && ident.Name == "event" && len(node.Args) == 5 {
					collect(node.Args[4])
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("find the payload keys: %w", err)
	}
	keys := make([]PayloadKey, 0, len(found))
	for key := range found {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Key != keys[j].Key {
			return keys[i].Key < keys[j].Key
		}
		return keys[i].Package < keys[j].Package
	})
	return keys, nil
}

// parseDirectory parses the non-test Go files of one directory, in name
// order.
func parseDirectory(directory string, mode parser.Mode) ([]*ast.File, error) {
	matches, err := filepath.Glob(filepath.Join(directory, "*.go"))
	if err != nil {
		return nil, err
	}
	slices.Sort(matches)
	var files []*ast.File
	for _, match := range matches {
		if strings.HasSuffix(match, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), match, nil, mode)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", match, err)
		}
		files = append(files, file)
	}
	return files, nil
}
