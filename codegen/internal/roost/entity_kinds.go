package roost

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// 一个完整 EntityID 里随实体类型定的有三样：Kind、分类的低两位、Remote 位。它们是存储身份：类型用某一组值
// 建过实体之后，这组值就不能变，Kind 也不能再给别的类型，否则新建出的 ID 与已经存下的对不上。
// 伴生的号由生成器分配、记在清单的 kinds 里；手写实体的三样写在源码里，这里把它们登记进清单的 entities，
// 之后每次 generate 和 roost id check 都拿当前声明对照登记。
//
// 这里读源码只是为了第一次登记和提早报错，读得准不准不决定身份对不对。Kind 的真实取值只有编译器知道
// （别的包的常量、未导出的常量、按构建目标声明的常量），所以每个登记了的实体，接线文件里都有一行只在常量
// 等于登记的号时才编译得过的声明，生成在实体自己的包里，见 codegen/internal/entity。分类位和 Remote 位由注册表
// 决定，生成的 registry 在启动注册完成后对照运行时实际建出的 EntityID，见 codegen/internal/registry。

// recordableKind 给出这个标记能登记的那个 Kind。Kind 在每个构建目标上必须是同一个数，
// 各目标读出不同的值、读不出又没写 id=、或几处依据对不上，都返回说明原因的错误。
// 标记上的 id= 与读出的常量不同也算对不上：运行时注册的是常量，id= 写的就不是这个类型的号，
// 留着它，扫描会把一个没人注册的号当成有人占着。
func (k projectEntityKind) recordableKind() (int64, error) {
	var exact, loose []int64
	var perTarget, described []string
	for _, use := range k.kinds {
		switch use.Evidence {
		case EvidenceExact:
			exact = append(exact, use.ID)
			described = append(described, fmt.Sprintf("%d read from its kind constant", use.ID))
		case EvidencePerTarget:
			perTarget = append(perTarget, fmt.Sprintf("%d on %s", use.ID, listTargets(use.Targets)))
		default:
			known := false
			for _, id := range loose {
				known = known || id == use.ID
			}
			if !known {
				loose = append(loose, use.ID)
			}
			if len(use.Targets) > 0 {
				described = append(described, fmt.Sprintf("%d read on %s", use.ID, listTargets(use.Targets)))
			} else {
				described = append(described, fmt.Sprintf("%d written as id=", use.ID))
			}
		}
	}
	switch {
	case len(perTarget) > 0:
		return 0, fmt.Errorf("entity %s (%s): its kind constant is not the same number on every build target (%s). A kind is part of every EntityID and all targets share the stored data; declare one number for all of them",
			k.name, k.file, strings.Join(perTarget, "; "))
	case len(exact) == 1 && len(loose) == 0:
		return exact[0], nil
	case len(exact) == 0 && len(loose) == 1:
		return loose[0], nil
	case len(exact) == 0 && len(loose) == 0:
		return 0, fmt.Errorf("entity %s (%s): the value of its kind constant cannot be read here (it depends on another package or on unsafe), so the kind cannot be recorded. Write id=<n> on its //roost:entity marker; the entity's generated wiring then checks the constant against that number at compile time",
			k.name, k.file)
	default:
		return 0, fmt.Errorf("entity %s (%s): its kind is not one definite number (%s). Make the id= on its //roost:entity marker agree with its kind constant",
			k.name, k.file, strings.Join(described, "; "))
	}
}

// verifyEntityKinds 拿 game 下手写实体当前声明的 Kind、分类位、Remote 位对照清单。
// 返回还没登记、可以登记的实体；有实体的号与登记的不同、占了登记给别的类型或已经让出的号、
// 分类位或 Remote 位与登记的不同、或者号和分类本身读不确定时返回错误，这些都不登记。
// 生成的伴生定义不在这里核对，它们登记在清单的 kinds 里，由 generateDAOEntities 管。
func verifyEntityKinds(root string, ledger companionManifest) (map[string]entityRecord, error) {
	declared, err := projectEntityKinds(root)
	if err != nil {
		return nil, err
	}
	recordedTo := map[int64]string{}
	for name, record := range ledger.Entities {
		recordedTo[record.Kind] = name
	}
	companionOn := map[int64]string{}
	for name, allocation := range ledger.Kinds {
		companionOn[allocation.Kind] = name
	}
	companionEntity := map[string]string{}
	for name, allocation := range ledger.Kinds {
		companionEntity[allocation.Entity] = name
	}
	fresh := map[string]entityRecord{}
	// 清单按结构体名登记，一个名字、一个号都只对应一个类型。declaredIn、freshOn 记这一轮已经见过的声明。
	declaredIn := map[string]string{}
	freshOn := map[int64]projectEntityKind{}
	var joined error
	for _, e := range declared {
		if filepath.Base(e.file) == declaredEntityFile {
			continue
		}
		if other, twice := declaredIn[e.name]; twice {
			joined = errors.Join(joined, fmt.Errorf("the entities in %s and %s are both named %s. %s records identity by struct name, so one name is one type: rename one of them",
				other, e.file, e.name, companionManifestPath))
			continue
		}
		declaredIn[e.name] = e.file
		if dao := companionEntity[e.name]; dao != "" {
			joined = errors.Join(joined, fmt.Errorf("entity %s (%s) is named %s like the companion entity generated for %s (%s). %s records identity by struct name, so one name is one type: rename the hand-written one",
				e.name, e.file, e.name, dao, ledger.Kinds[dao].File, companionManifestPath))
			continue
		}
		kind, err := e.recordableKind()
		if err != nil {
			joined = errors.Join(joined, err)
			continue
		}
		recorded, known := ledger.Entities[e.name]
		if known && recorded.Kind != kind {
			joined = errors.Join(joined, fmt.Errorf("entity %s is recorded with kind %d in %s, but %s now declares kind %d. A kind is part of every EntityID built for the type, so it does not change: restore it. To move the type on purpose, run `roost id reassign %s --kind %d` (EntityIDs built with kind %d then stop resolving to %s and stored data is not migrated)",
				e.name, recorded.Kind, companionManifestPath, e.file, kind, e.name, kind, recorded.Kind, e.name))
			continue
		}
		bits, remote, err := e.identityBits()
		if err != nil {
			joined = errors.Join(joined, err)
			continue
		}
		switch {
		case known:
			joined = errors.Join(joined, identityBitsMismatch("entity "+e.name, e.file, "category="+e.category, e.name, recorded.CategoryBits, recorded.Remote, bits, remote))
		case recordedTo[kind] != "":
			joined = errors.Join(joined, fmt.Errorf("entity %s (%s) declares kind %d, which %s records for %s. A recorded kind is never handed to another type, even after that type is removed: EntityIDs built for it are still around. Give %s a free kind (roost id next entity); if %s is %s renamed, rename the entry under \"entities\" in %s",
				e.name, e.file, kind, companionManifestPath, recordedTo[kind], e.name, e.name, recordedTo[kind], companionManifestPath))
		case retiredOwner(ledger, kind) != "":
			joined = errors.Join(joined, fmt.Errorf("entity %s (%s) declares kind %d, which is retired in %s: %s gave it up through roost id reassign and EntityIDs built with it are still around. Give %s a free kind (roost id next entity). No command hands a retired kind to another type; if no EntityID was ever built with kind %d, remove its entry from \"retired\" in %s by hand",
				e.name, e.file, kind, companionManifestPath, retiredOwner(ledger, kind), e.name, kind, companionManifestPath))
		case companionOn[kind] != "":
			// 与清单里的伴生同号：不登记，由 generateDAOEntities 按读到的依据说明撞号。
		case freshOn[kind].name != "":
			joined = errors.Join(joined, fmt.Errorf("entities %s (%s) and %s (%s) both declare kind %d, and neither is recorded yet. A kind has one owner: give one of them a free kind (roost id next entity)",
				freshOn[kind].name, freshOn[kind].file, e.name, e.file, kind))
		default:
			fresh[e.name] = entityRecord{Kind: kind, CategoryBits: bits, Remote: remote}
			freshOn[kind] = e
		}
	}
	return fresh, joined
}

// retiredOwner 给出让出 kind 的类型，供报错用；早先的清单没记是谁时说“a type”。这个号没有被让出过时返回空串。
func retiredOwner(ledger companionManifest, kind int64) string {
	owner, retired := ledger.retiredBy(kind)
	if retired && owner == "" {
		return "a type"
	}
	return owner
}

// recordEntityKinds 是 generate 的一步：核对手写实体的 Kind、分类位、Remote 位，把新出现的实体登记进清单。
// 已登记的只核对、不改。
func recordEntityKinds(root string) error {
	ledger, err := readCompanionManifest(root)
	if err != nil {
		return err
	}
	fresh, err := verifyEntityKinds(root, ledger)
	if err != nil {
		return err
	}
	if len(fresh) == 0 {
		return nil
	}
	if ledger.Entities == nil {
		ledger.Entities = map[string]entityRecord{}
	}
	for name, record := range fresh {
		ledger.Entities[name] = record
	}
	return writeCompanionManifest(root, ledger)
}

func writeCompanionManifest(root string, ledger companionManifest) error {
	sort.Slice(ledger.Retired, func(i, j int) bool { return ledger.Retired[i].Kind < ledger.Retired[j].Kind })
	body, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return err
	}
	// 整份替换：写到一半停下，留下的是原来那份，不是半份清单。
	return writeAtomic(filepath.Join(root, filepath.FromSlash(companionManifestPath)), append(body, '\n'), 0644)
}

// entityScaffoldIdentity 把 roost add entity 的 -category / -remote 换成骨架里的写法：标记上的
// category=（和 remote=managed），以及嵌入的基类。分类只收框架的几个分类名；托管实体固定在 EntityCategoryRemote。
func entityScaffoldIdentity(category, remote string) (marker, base string, err error) {
	managed := false
	switch strings.ToLower(strings.TrimSpace(remote)) {
	case "", "none":
	case "managed":
		managed = true
	default:
		return "", "", fmt.Errorf("-remote %q is not one of none|managed", remote)
	}
	name := "Other"
	if managed {
		name = "Remote"
	}
	if given := strings.TrimSpace(category); given != "" {
		key := strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(strings.TrimPrefix(given, "entity."), "EntityCategory"), "_", ""))
		found := ""
		for full := range frameworkCategories {
			if short := strings.TrimPrefix(full, "EntityCategory"); strings.ToLower(short) == key {
				found = short
			}
		}
		if found == "" {
			return "", "", fmt.Errorf("-category %q is not one of world|player_scoped|player|other|remote (a category of your own is written on the //roost:entity marker by hand, before the first roost generate)", category)
		}
		if managed && found != "Remote" {
			return "", "", fmt.Errorf("-remote managed puts the entity in entity.EntityCategoryRemote; drop -category %s", category)
		}
		name = found
	}
	marker, base = "category=entity.EntityCategory"+name, "*entity.EntityBase"
	if managed {
		marker, base = marker+" remote=managed", "*entity.RemoteEntityBase"
	}
	return marker, base, nil
}

// adoptAuthoredEntityIdentity 用在模板实例化里。模板先用 roost add entity 的骨架接线，再把实体文件整份换成
// 自己的写法，分类和托管方式以模板写的为准；两步之间装模块时的刷新可能已经按骨架的缺省登记了。
// 工程还没建完，没有任何数据，这里把 rel 这个文件里实体的登记改成模板写的声明，走的是 roost id reassign 的入口。
// Kind 不在这里改：模板写的号与登记的不同，留给 generate 的核对报出来。
func adoptAuthoredEntityIdentity(root string, m Manifest, rel string) error {
	if !strings.HasPrefix(filepath.ToSlash(rel), "game/entities/") {
		return nil
	}
	ledger, err := readCompanionManifest(root)
	if err != nil || len(ledger.Entities) == 0 {
		return err
	}
	declared, err := projectEntityKinds(root)
	if err != nil {
		return err
	}
	for _, e := range declared {
		recorded, known := ledger.Entities[e.name]
		if e.file != filepath.ToSlash(rel) || !known {
			continue
		}
		kind, err := e.recordableKind()
		if err != nil || kind != recorded.Kind {
			continue
		}
		bits, remote, err := e.identityBits()
		if err != nil || (bits == recorded.CategoryBits && remote == recorded.Remote) {
			continue
		}
		if _, err := ReassignEntityKind(root, m, e.name, 0); err != nil {
			return err
		}
	}
	return nil
}
