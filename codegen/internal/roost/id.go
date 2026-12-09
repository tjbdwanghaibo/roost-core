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
	// 或常量只在 Targets 列出的目标上读出它、别的目标读不出。它照样占号、照样查重。
	EvidenceUnverified
	// EvidencePerTarget：常量在不同构建目标上读出了不同的值，这是其中一个，Targets 列出取它的目标。
	// Kind 不允许这样声明（verifyEntityKinds 拒绝），这里照样登记每个取值，报错时好列出来，分号也避开它们。
	EvidencePerTarget
	// EvidenceReserved：清单里留着的号，不是当前源码里的一处声明。两种：登记给手写实体的号（声明还在时
	// 源码里那一处另算，声明删了号也留着），和经 roost id reassign 让出的号。它们占号，不再分给新的类型，
	// 但不参与查重；谁能用、谁不能用由 verifyEntityKinds 对照清单判断。
	EvidenceReserved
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
		// 实体标记占的号由 entityMarkerKinds 给出：注册用的是 entityKind= 常量的值，id= 只是把这个值写给扫描看。
		for _, line := range entityMarkerLinePattern.FindAll(raw, -1) {
			rel, _ := filepath.Rel(root, path)
			for _, use := range entityMarkerKinds(line, func() map[string]constReading {
				dir := filepath.Dir(path)
				consts, ok := constsByDir[dir]
				if !ok {
					consts = integerConsts(dir)
					constsByDir[dir] = consts
				}
				return consts
			}) {
				use.File = filepath.ToSlash(rel)
				uses = append(uses, use)
			}
		}
		for _, match := range markerIDPattern.FindAllSubmatch(raw, -1) {
			id, _ := strconv.ParseInt(string(match[3]), 10, 64)
			kind := string(match[1])
			if kind == "entity" {
				continue
			}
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
	for _, record := range companions.Entities {
		uses = append(uses, IDUse{Kind: "entity", ID: record.Kind, File: companionManifestPath, Evidence: EvidenceReserved})
	}
	for _, retired := range companions.Retired {
		uses = append(uses, IDUse{Kind: "entity", ID: retired.Kind, File: companionManifestPath, Evidence: EvidenceReserved})
	}
	sort.Slice(uses, func(i, j int) bool {
		if uses[i].Kind == uses[j].Kind {
			return uses[i].ID < uses[j].ID
		}
		return uses[i].Kind < uses[j].Kind
	})
	return uses, err
}

// entityMarkerKinds 给出一行 //roost:entity 标记占的 Kind，每个号带着依据的确定程度（File 由调用方填）。
// 标记只写 id= 时就是那个数。写了 entityKind=<本包常量> 时以常量为准，consts 给出它在各构建目标上读到的值：
// 每个目标都读出同一个值，就是这个值；各目标不同，每个取值各算一个；有目标读不出，读到的那个值只算未核对。
// id= 与常量读到的值对不上时另算一个未核对的号：它占着号、参与查重，但运行时注册的不是它。
func entityMarkerKinds(line []byte, consts func() map[string]constReading) []IDUse {
	declared, hasID := int64(0), false
	if match := markerIDPattern.FindSubmatch(line); match != nil && string(match[1]) == "entity" {
		declared, _ = strconv.ParseInt(string(match[3]), 10, 64)
		hasID = true
	}
	ref := entityKindRefPattern.FindSubmatch(line)
	if ref == nil {
		if !hasID {
			return nil
		}
		return []IDUse{{Kind: "entity", ID: declared}}
	}
	reading := consts()[string(ref[1])]
	evidence := EvidencePerTarget
	if _, exact := reading.exact(); exact {
		evidence = EvidenceExact
	} else if len(reading.Values) == 1 {
		evidence = EvidenceUnverified
	}
	var uses []IDUse
	for _, value := range reading.Values {
		use := IDUse{Kind: "entity", ID: value.Value, Evidence: evidence}
		if evidence != EvidenceExact {
			use.Targets = value.Targets
		}
		uses = append(uses, use)
		hasID = hasID && declared != value.Value
	}
	if hasID {
		uses = append(uses, IDUse{Kind: "entity", ID: declared, Evidence: EvidenceUnverified})
	}
	return uses
}

func CheckIDs(root string, m Manifest) error {
	uses, err := ScanIDs(root)
	if err != nil {
		return err
	}
	seen := map[string]IDUse{}
	var joined error
	for _, use := range uses {
		if use.Evidence == EvidenceReserved {
			continue
		}
		key := fmt.Sprintf("%s:%d", use.Kind, use.ID)
		if previous, ok := seen[key]; !ok {
			seen[key] = use
		} else {
			joined = errors.Join(joined, fmt.Errorf("duplicate %s id %d: %s and %s", use.Kind, use.ID, previous.File, use.File))
		}
		space, ok := m.IDs[use.Kind]
		if ok && !idInConfiguredSpace(space, use.ID) {
			joined = errors.Join(joined, fmt.Errorf("%s id %d in %s is outside every configured range", use.Kind, use.ID, use.File))
		}
	}
	// 实体的 Kind、分类位、Remote 位对照清单里登记的核对；还没登记的不算错，登记由 roost generate 做。
	ledger, err := readCompanionManifest(root)
	if err != nil {
		return errors.Join(joined, err)
	}
	if _, err := verifyEntityKinds(root, ledger); err != nil {
		joined = errors.Join(joined, err)
	}
	if err := verifyRecordedCompanionIdentities(root, ledger); err != nil {
		joined = errors.Join(joined, err)
	}
	// 伴生的生成定义跟着清单走，上面的号不同要么是没写完的换号，要么是手改。
	names := make([]string, 0, len(ledger.Kinds))
	for name := range ledger.Kinds {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		allocation := ledger.Kinds[name]
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(allocation.File)))
		if err != nil || !strings.HasPrefix(string(raw), "// Code generated by roost-codegen.") {
			continue // 声明删了、定义还没生成、或路径上是手写文件：都由 generate 处理。
		}
		if _, err := definitionOutOfStep(ledger, name, allocation, raw); err != nil {
			joined = errors.Join(joined, err)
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
