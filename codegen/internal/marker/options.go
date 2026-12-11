package marker

import (
	"fmt"
	"go/ast"
	"go/token"
	"slices"
	"strings"
)

// Spec is the option vocabulary of one marker kind: what may follow
// "//roost:<Kind>".
//
// Every generator used to split the options itself, and most of them kept
// whatever keys they recognised and dropped the rest. A misspelt key was then
// read as "not written" and replaced by the default: `durabilty=strict`
// generated an async handler, `dbscop=sid` wrote into the global database,
// and nothing was reported. Parse is now the one place
// options are split, and it refuses anything outside the vocabulary.
type Spec struct {
	// Kind is the marker name after the prefix, e.g. "nest".
	Kind string
	// Keys are accepted as key=value.
	Keys []string
	// Flags are accepted as a bare word; Parse records them with value "true".
	// A name may be both a key and a flag (nest's `sync` / `sync=true`).
	Flags []string
	// Renamed maps a retired key to its replacement. The old spelling is
	// refused with a pointer to the new one rather than silently aliased.
	Renamed map[string]string
	// Removed maps a retired key that has no one-to-one replacement to what to
	// write instead. It is refused with that explanation rather than reported
	// as an unknown key, so an existing marker says why it stopped working.
	Removed map[string]string
}

// The marker kinds that take options. Each generator validates its own kinds
// against these; TestEveryMarkerRefusesAMisspeltKey feeds each one a typo
// through the generator that owns it.
var (
	Endpoint  = Spec{Kind: "endpoint", Keys: []string{"nest", "target"}}
	Nest      = Spec{Kind: "nest", Keys: []string{"rollback", "durability", "completion", "sync", "target", "targets"}, Flags: []string{"sync"}}
	Dao       = Spec{Kind: "dao", Keys: []string{"coll", "db", "dbscope", "schema"}, Flags: []string{"nocoll"}}
	RedisDao  = Spec{Kind: "redisdao", Keys: []string{"mode", "key", "key_type", "prefix", "version", "ttl", "name"}}
	Attribute = Spec{Kind: "attribute", Keys: []string{"index", "max"}}
	Proto     = Spec{Kind: "proto", Keys: []string{"package", "go_package"}}
	Protocol  = Spec{Kind: "protocol", Keys: []string{"group", "handler", "controller", "domain"}}
	Msg       = Spec{Kind: "msg", Keys: []string{"id", "name", "tags", "handler", "controller", "domain"}}
	View      = Spec{Kind: "view", Keys: []string{"group"}}
	// side= 是表所属的端（c 只给客户端、s 只给服务端，缺省两端都要）；layout=kv 是竖排键值写法（只用于 object）。
	Table  = Spec{Kind: "table", Keys: []string{"name", "file", "json", "key", "side"}}
	Object = Spec{Kind: "object", Keys: []string{"name", "file", "json", "side", "layout"}}
	// RPC covers both places the marker goes: service_type / capability on
	// the interface, affinity / route / reliable on a method. route is both a
	// flag (the key is the parameter named target) and a key (route=<param>).
	RPC = Spec{
		Kind: "rpc", Keys: []string{"service_type", "capability", "affinity", "route"}, Flags: []string{"reliable", "route"},
		// 槽位表已移除：shard= 的参数是编码槽位的业务号，route 的键是
		// 完整 Entity ID，不是同一个值，所以不按 Renamed 自动指过去。
		Removed: map[string]string{"shard": "slot tables were removed; a method on an existing entity carries //roost:rpc route " +
			"(the key is its int64 parameter target, a full entity id) or route=<param>, and a create method carries no route"},
	}
	Entity = Spec{
		Kind: "entity",
		Keys: []string{"id", "category", "businessPool", "remote", "noPersist", "lifetime", "sync", "syncNamespace", "syncPacker", "subjectPacker", "service", "preload", "preload_order", "snapshots", "ownership", "companionOf"},
		// Renamed: the value is the wire namespace every update
		// of the subject carries, and "topic" suggested a bus that does not exist.
		Renamed: map[string]string{"syncTopic": "syncNamespace"},
		// 实体的 Kind 只写在 id= 上，常量由 entity 生成器按它声明。
		Removed: map[string]string{"entityKind": "the kind of an entity is the id= on its marker, and the generated wiring declares the constant " +
			"EntityKind<Type> from it; drop entityKind= and the constant you declared by hand, and refer to EntityKind<Type>"},
	}
	Mirror = Spec{Kind: "mirror", Keys: []string{"entityKind", "coll"}}
	// Web: method / path / body are required; headers / compress / errors /
	// status are optional (webroute checks the required ones itself).
	Web      = Spec{Kind: "web", Keys: []string{"method", "path", "body", "headers", "compress", "errors", "status"}}
	Register = Spec{Kind: "register", Keys: []string{"phase", "order"}}
	// Listen 标在实体或组件的方法上，登记实体事件监听（entity 生成器）；priority 缺省 0，大的先执行。
	Listen = Spec{Kind: "listen", Keys: []string{"priority"}}
)

// Specs is every marker kind that takes options.
var Specs = []Spec{Endpoint, Nest, Dao, RedisDao, Attribute, Proto, Protocol, Msg, View, Table, Object, RPC, Entity, Mirror, Web, Register, Listen}

// known lists the vocabulary for error messages: keys as "key=", flags bare.
func (s Spec) known() string {
	names := make([]string, 0, len(s.Keys)+len(s.Flags))
	for _, key := range s.Keys {
		names = append(names, key+"=")
	}
	for _, flag := range s.Flags {
		names = append(names, flag)
	}
	return strings.Join(names, " ")
}

// Parse splits the options that follow the marker (the text after
// "//roost:<Kind>") into a map. It refuses an unknown or renamed key, a key
// given twice, a bare word that is not a flag and a flag given a value that
// is not also a key. The error names the offending token but not the
// position; callers add file:line (CheckFile does).
func (s Spec) Parse(body string) (map[string]string, error) {
	options := make(map[string]string)
	for _, token := range strings.Fields(body) {
		key, value, hasValue := strings.Cut(token, "=")
		if newKey, renamed := s.Renamed[key]; renamed {
			return nil, fmt.Errorf("marker option %q was renamed: write %s=%s", key, newKey, value)
		}
		if instead, removed := s.Removed[key]; removed {
			return nil, fmt.Errorf("marker option %q was removed: %s", key, instead)
		}
		isKey, isFlag := slices.Contains(s.Keys, key), slices.Contains(s.Flags, key)
		switch {
		case key == "":
			return nil, fmt.Errorf("invalid marker option %q (known: %s)", token, s.known())
		case !isKey && !isFlag:
			return nil, fmt.Errorf("unknown marker option %q in %s%s (known: %s)", key, Prefix, s.Kind, s.known())
		case hasValue && !isKey:
			return nil, fmt.Errorf("invalid marker option %q: %s is a bare flag, write %s%s %s", token, key, Prefix, s.Kind, key)
		case !hasValue && !isFlag:
			return nil, fmt.Errorf("invalid marker option %q: want key=value, e.g. %s=<value> (known: %s)", token, key, s.known())
		}
		if _, dup := options[key]; dup {
			return nil, fmt.Errorf("duplicate marker option %q", key)
		}
		if !hasValue {
			value = "true"
		}
		options[key] = value
	}
	return options, nil
}

// cutKind returns the options after "//roost:<kind>" when line is exactly
// that marker: "//roost:protocol" is not a "proto" marker and "//roost:daox"
// is not a "dao" marker.
func cutKind(line, kind string) (string, bool) {
	rest, ok := Cut(line, kind)
	if !ok || (rest != "" && rest[0] != ' ' && rest[0] != '\t') {
		return "", false
	}
	return rest, true
}

// CheckFile validates the options of every marker of the given kinds in
// file and reports the first bad one as "path:line: ...". Generators call it
// right after parsing a source file, before they read any option, so a typo
// fails the run instead of turning into a default.
func CheckFile(fset *token.FileSet, file *ast.File, specs ...Spec) error {
	for _, group := range file.Comments {
		for _, comment := range group.List {
			for _, spec := range specs {
				body, ok := cutKind(comment.Text, spec.Kind)
				if !ok {
					continue
				}
				if _, err := spec.Parse(body); err != nil {
					position := fset.Position(comment.Pos())
					return fmt.Errorf("%s:%d: %w", position.Filename, position.Line, err)
				}
			}
		}
	}
	return nil
}
