package roost

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	codeerr "github.com/tjbdwanghaibo/roost-core/codegen/internal/errcode"
)

var markerIDPattern = regexp.MustCompile(`//(?:roost|cube):(msg|push|entity|component|errcode)[^\n]*\b(id|kind|type|code)=([0-9]+)`)

// entityMarkerLinePattern 取出每一行实体标记；entityKindRefPattern 取标记里 entityKind= 引用的本包常量名。
var (
	entityMarkerLinePattern = regexp.MustCompile(`//(?:roost|cube):entity\b[^\n]*`)
	entityKindRefPattern    = regexp.MustCompile(`\bentityKind=([A-Za-z_][A-Za-z0-9_]*)(?:\s|$)`)
)

// IDEvidence 说明一个号的依据有多确定。
type IDEvidence int

const (
	// EvidenceExact：号直接写在标记上，或 entityKind= 的常量在每个构建目标上都读出这同一个值。
	EvidenceExact IDEvidence = iota
	// EvidenceUnverified：号有依据，但不是每个构建目标都核对得了：实体标记上的 id= 而常量没有读出这个值，
	// 或常量只在 Targets 列出的目标上读出它、别的目标读不出。它照样占号、照样查重，但不能据此改别人已落盘的号。
	EvidenceUnverified
	// EvidencePerTarget：常量在不同构建目标上读出了不同的值，这是其中一个，Targets 列出取它的目标。
	// 它照样占号；两个这样的号相同不算重复，因为它们未必出现在同一个构建目标上，那种重复由生成的 registry 在编译期报出。
	EvidencePerTarget
)

type IDUse struct {
	Kind     string
	ID       int64
	File     string
	Evidence IDEvidence
	Targets  []string
}

func ScanIDs(root string) ([]IDUse, error) {
	var uses []IDUse
	constsByDir := map[string]map[string]constReading{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "vendor", "bin", "dist":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// 注册用的是 entityKind= 常量的值，id= 只是把这个值写给扫描看。带 entityKind= 的实体标记在这里登记：
		// 常量在每个构建目标上的取值都占着 Kind，否则伴生分号会分到它，那个目标上 registry 编译失败。
		// 每个号带着依据的确定程度，改已落盘的伴生号时要看它，见 IDEvidence。
		var handled [][2]int
		for _, span := range entityMarkerLinePattern.FindAllIndex(raw, -1) {
			line := raw[span[0]:span[1]]
			ref := entityKindRefPattern.FindSubmatch(line)
			if ref == nil {
				continue
			}
			handled = append(handled, [2]int{span[0], span[1]})
			declared, hasID := int64(0), false
			if match := markerIDPattern.FindSubmatch(line); match != nil {
				declared, _ = strconv.ParseInt(string(match[3]), 10, 64)
				hasID = true
			}
			dir := filepath.Dir(path)
			consts, ok := constsByDir[dir]
			if !ok {
				consts = integerConsts(dir)
				constsByDir[dir] = consts
			}
			reading := consts[string(ref[1])]
			rel, _ := filepath.Rel(root, path)
			file := filepath.ToSlash(rel)
			evidence := EvidencePerTarget
			if _, exact := reading.exact(); exact {
				evidence = EvidenceExact
			} else if len(reading.Values) == 1 {
				evidence = EvidenceUnverified
			}
			for _, value := range reading.Values {
				use := IDUse{Kind: "entity", ID: value.Value, File: file, Evidence: evidence}
				if evidence != EvidenceExact {
					use.Targets = value.Targets
				}
				uses = append(uses, use)
				hasID = hasID && declared != value.Value
			}
			if hasID {
				uses = append(uses, IDUse{Kind: "entity", ID: declared, File: file, Evidence: EvidenceUnverified})
			}
		}
		for _, match := range markerIDPattern.FindAllSubmatchIndex(raw, -1) {
			inEntityMarker := false
			for _, span := range handled {
				if match[0] >= span[0] && match[0] < span[1] {
					inEntityMarker = true
				}
			}
			if inEntityMarker {
				continue
			}
			id, _ := strconv.ParseInt(string(raw[match[6]:match[7]]), 10, 64)
			kind := string(raw[match[2]:match[3]])
			if kind == "msg" || kind == "push" {
				kind = "protocol"
			}
			rel, _ := filepath.Rel(root, path)
			uses = append(uses, IDUse{Kind: kind, ID: id, File: filepath.ToSlash(rel)})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// error codes are read by the errcode generator's own
	// AST scan. A regex here used to miss `ec.Define(…)` under an aliased
	// import (so roost id next / roost add errcode handed out a code that
	// generation then rejected as a duplicate) and count `errcode.Define(…`
	// inside comments and strings (so roost id check reported duplicates that
	// do not exist).
	defs, err := codeerr.ScanDefinitions(root)
	if err != nil {
		return nil, fmt.Errorf("scan errcode definitions: %w", err)
	}
	for _, def := range defs {
		uses = append(uses, IDUse{Kind: "errcode", ID: int64(def.Code), File: def.File})
	}
	// 删除伴生声明不会回收 kind。仍在使用的生成定义只计一次；别的类型若占了保留号，CheckIDs 报冲突。
	companions, err := readCompanionManifest(root)
	if err != nil {
		return nil, err
	}
	for _, allocation := range companions.Kinds {
		active := false
		for _, use := range uses {
			if use.Kind == "entity" && use.ID == allocation.Kind && use.File == allocation.File {
				active = true
				break
			}
		}
		if !active {
			uses = append(uses, IDUse{Kind: "entity", ID: allocation.Kind, File: companionManifestPath})
		}
	}
	sort.Slice(uses, func(i, j int) bool {
		if uses[i].Kind == uses[j].Kind {
			return uses[i].ID < uses[j].ID
		}
		return uses[i].Kind < uses[j].Kind
	})
	return uses, err
}

func CheckIDs(root string, m Manifest) error {
	uses, err := ScanIDs(root)
	if err != nil {
		return err
	}
	seen := map[string]IDUse{}
	var joined error
	for _, use := range uses {
		key := fmt.Sprintf("%s:%d", use.Kind, use.ID)
		if previous, ok := seen[key]; !ok {
			seen[key] = use
		} else if previous.Evidence != EvidencePerTarget || use.Evidence != EvidencePerTarget {
			joined = errors.Join(joined, fmt.Errorf("duplicate %s id %d: %s and %s", use.Kind, use.ID, previous.File, use.File))
			if previous.Evidence == EvidencePerTarget {
				seen[key] = use
			}
		}
		space, ok := m.IDs[use.Kind]
		if ok && !idInConfiguredSpace(space, use.ID) {
			joined = errors.Join(joined, fmt.Errorf("%s id %d in %s is outside every configured range", use.Kind, use.ID, use.File))
		}
	}
	return joined
}

func idInConfiguredSpace(space IDSpace, id int64) bool {
	if space.Min > 0 && id >= space.Min && id <= space.Max {
		return true
	}
	for _, configured := range space.Groups {
		if id >= configured.Min && id <= configured.Max {
			return true
		}
	}
	return false
}

func NextID(root string, m Manifest, kind, group string) (int64, error) {
	space, ok := m.IDs[kind]
	if !ok {
		return 0, fmt.Errorf("id space %q is not configured", kind)
	}
	rangeSpec := IDRange{Min: space.Min, Max: space.Max}
	if group != "" {
		var exists bool
		rangeSpec, exists = space.Groups[group]
		if !exists {
			return 0, fmt.Errorf("id group %q is not configured for %s", group, kind)
		}
	}
	if rangeSpec.Min <= 0 || rangeSpec.Max < rangeSpec.Min {
		return 0, fmt.Errorf("id space %s has no usable range", kind)
	}
	uses, err := ScanIDs(root)
	if err != nil {
		return 0, err
	}
	used := map[int64]bool{}
	for _, use := range uses {
		if use.Kind == kind {
			used[use.ID] = true
		}
	}
	for id := rangeSpec.Min; id <= rangeSpec.Max; id++ {
		if !used[id] {
			return id, nil
		}
	}
	return 0, fmt.Errorf("id space %s is exhausted", kind)
}
