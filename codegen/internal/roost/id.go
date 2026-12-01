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

type IDUse struct {
	Kind string
	ID   int64
	File string
}

func ScanIDs(root string) ([]IDUse, error) {
	var uses []IDUse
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
		for _, match := range markerIDPattern.FindAllSubmatch(raw, -1) {
			id, _ := strconv.ParseInt(string(match[3]), 10, 64)
			kind := string(match[1])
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
		if previous, ok := seen[key]; ok {
			joined = errors.Join(joined, fmt.Errorf("duplicate %s id %d: %s and %s", use.Kind, use.ID, previous.File, use.File))
		} else {
			seen[key] = use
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
