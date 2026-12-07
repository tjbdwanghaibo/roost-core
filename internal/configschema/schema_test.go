package configschema

import (
	"errors"
	"math"
	"sort"
	"strings"
	"testing"
	"time"
)

type budget struct {
	Timeout     time.Duration `config:"timeout" min:"1ns"`
	MaxAttempts uint32        `config:"max_attempts" min:"1" max:"1000"`
}

type identity struct {
	Sid int32 `config:"sid" min:"1"`
}

type sample struct {
	identity
	Workers  int           `config:"demo.workers" default:"2" min:"1" example:"8" help:"worker 数"`
	Lease    time.Duration `config:"demo.lease" default:"30s" min:"1ns"`
	Mode     string        `config:"demo.mode" default:"core" enum:"core|jetstream"`
	Database string        `config:"demo.database" required:"true" example:"game"`
	Secret   string        `config:"demo.secret" secret:"true"`
	Peers    []string      `config:"demo.peers" example:"[]"`
	Ratio    float64       `config:"demo.ratio" max:"1"`
	Wal      struct {
		Dir string `config:"dir" example:"data/wal"`
	} `config:"demo.wal" help:"WAL 目录"`
	Defaults budget                       `config:"demo.step_defaults,closed"`
	Steps    map[string]map[string]budget `config:"demo.steps" example:"{}"`
}

func (s *sample) ValidateConfig(production bool) error {
	if s.Workers > 100 {
		return errors.New("config: demo.workers too many for demo")
	}
	return nil
}

func source(t *testing.T, flat map[string]any) Source {
	t.Helper()
	nested := map[string]any{}
	for key, value := range flat {
		node := nested
		parts := strings.Split(key, ".")
		for _, part := range parts[:len(parts)-1] {
			next, ok := node[part].(map[string]any)
			if !ok {
				next = map[string]any{}
				node[part] = next
			}
			node = next
		}
		node[parts[len(parts)-1]] = value
	}
	return NewMapSource(nested)
}

func TestDecodeAppliesDefaultsAndReadsValues(t *testing.T) {
	var got sample
	err := Decode(source(t, map[string]any{
		"sid": 7, "demo.database": "game", "demo.peers": "a, b,", "demo.mode": " JetStream ",
		"demo.wal.dir": "x", "demo.steps.gift.debit.max_attempts": 15, "demo.lease": "2s",
	}), &got, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sid != 7 || got.Workers != 2 || got.Lease != 2*time.Second || got.Mode != "jetstream" || got.Wal.Dir != "x" ||
		strings.Join(got.Peers, "|") != "a|b" || got.Steps["gift"]["debit"].MaxAttempts != 15 {
		t.Fatalf("decoded %+v", got)
	}
}

func TestDecodeReportsEveryBadKeyByName(t *testing.T) {
	var got sample
	err := Decode(source(t, map[string]any{
		"sid": 0, "demo.workers": "8k", "demo.lease": 15, "demo.mode": "nats", "demo.ratio": 1.5,
		"demo.steps.gift.debit.retries": 3, "demo.steps.gift.credit.max_attempts": 0, "demo.step_defaults.timeout_ms": 5,
		"demo.steps.solo": 5,
	}), &got, false)
	for _, want := range []string{
		"sid must be positive", "demo.workers must be a whole number", "demo.lease = 15 needs a unit",
		"demo.mode must be one of core, jetstream", "demo.ratio must be at most 1", "demo.database is required",
		"demo.steps.gift.debit.retries is not a known key", "demo.steps.gift.credit.max_attempts must be positive",
		"demo.step_defaults.timeout_ms is not a known key", "demo.steps.solo must be a map",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Decode error = %v\nwant it to contain %q", err, want)
		}
	}
}

func TestDecodeRunsValidateConfigOnlyAfterDeclarationsPass(t *testing.T) {
	var got sample
	err := Decode(source(t, map[string]any{"sid": 1, "demo.database": "g", "demo.workers": 200}), &got, false)
	if err == nil || !strings.Contains(err.Error(), "too many for demo") {
		t.Fatalf("Decode = %v, want ValidateConfig's error", err)
	}
}

func TestProductionSecrets(t *testing.T) {
	for _, value := range []any{nil, "", "dev-123"} {
		flat := map[string]any{"sid": 1, "demo.database": "g"}
		if value != nil {
			flat["demo.secret"] = value
		}
		var got sample
		if err := Decode(source(t, flat), &got, true); err == nil || !strings.Contains(err.Error(), "production requires non-dev demo.secret") {
			t.Errorf("secret %v: Decode = %v", value, err)
		}
		if err := Decode(source(t, flat), &got, false); err != nil {
			t.Errorf("secret %v outside production: Decode = %v", value, err)
		}
	}
}

func TestDataSchemaChecksLikeTheStruct(t *testing.T) {
	typed := MustOf(sample{})
	data := Schema{Keys: typed.Keys}
	bad := source(t, map[string]any{"demo.lease": 15, "demo.steps.gift.debit.retries": 3, "demo.mode": "x"})
	got := errors.Join(data.Check(bad, false)...)
	for _, want := range []string{"demo.lease = 15 needs a unit", "demo.steps.gift.debit.retries is not a known key", "demo.mode must be one of", "demo.database is required"} {
		if got == nil || !strings.Contains(got.Error(), want) {
			t.Errorf("Check = %v, want %q", got, want)
		}
	}
	if unknown := data.Unknown(source(t, map[string]any{"demo.wokers": 1, "demo.workers": 1, "other.key": 1})); strings.Join(unknown, ",") != "demo.wokers" {
		t.Errorf("Unknown = %v, want [demo.wokers]", unknown)
	}
}

func TestMergeRefusesConflictingDeclarations(t *testing.T) {
	type a struct {
		X int `config:"s.x" default:"1"`
	}
	type b struct {
		X int `config:"s.x" default:"2"`
	}
	if _, err := Merge(MustOf(a{}), MustOf(a{})); err != nil {
		t.Fatalf("identical declarations: %v", err)
	}
	if _, err := Merge(MustOf(a{}), MustOf(b{})); err == nil || !strings.Contains(err.Error(), "s.x") {
		t.Fatalf("conflicting declarations: %v", err)
	}
}

func TestOfRefusesBadDeclarations(t *testing.T) {
	type badDefault struct {
		X time.Duration `config:"s.x" default:"15"`
	}
	type outOfRange struct {
		X int `config:"s.x" default:"0" min:"1"`
	}
	type untagged struct {
		X int
	}
	for _, value := range []any{badDefault{}, outOfRange{}, untagged{}} {
		if _, err := Of(value); err == nil {
			t.Errorf("Of(%T) = nil error", value)
		}
	}
}

func TestStarterYAML(t *testing.T) {
	got := MustOf(sample{}).StarterYAML(nil)
	want := "demo:\n  # worker 数\n  workers: 8\n  database: game\n  peers: []\n  # WAL 目录\n  wal:\n    dir: data/wal\n  steps: {}\n"
	if got != want {
		t.Fatalf("StarterYAML =\n%s\nwant\n%s", got, want)
	}
}

func TestOptionalSecretKeepsProductionValidation(t *testing.T) {
	type optional struct {
		Token string `config:"token" secret:"optional"`
	}
	schema := MustOf(optional{})
	if !schema.Keys[0].Secret || !schema.Keys[0].SecretOptional {
		t.Fatal("optional secret lost redaction declaration")
	}
	for _, value := range []string{"", "secret-value", "dev-value"} {
		var got optional
		err := Decode(source(t, map[string]any{"token": value}), &got, true)
		if (err != nil) != strings.HasPrefix(value, "dev-") {
			t.Fatalf("optional secret %q: %v", value, err)
		}
	}
}

func TestNonFiniteAndOverflowingConfigNumbersAreRejected(t *testing.T) {
	for _, raw := range []any{"NaN", "+Inf", math.NaN(), math.Inf(-1)} {
		if got, err := ParseFloat("ratio", raw); err == nil {
			t.Errorf("nonfinite %v accepted: %v", raw, got)
		}
	}
	for _, raw := range []any{uint64(1) << 63, uint64(math.MaxUint64), uint(math.MaxUint64)} {
		if got, err := ParseInt("count", raw); err == nil {
			t.Errorf("overflow %v accepted as %d", raw, got)
		}
	}
}
func TestUnderscoreClosedChecksBothSchemaForms(t *testing.T) {
	type cfg struct {
		Result struct {
			Wait int `config:"wait"`
		} `config:"saga.result_,closed"`
	}
	schema := MustOf(cfg{})
	src := source(t, map[string]any{"saga.result_wait": 1, "saga.result_typo": 2})
	for _, s := range []Schema{schema, {Keys: schema.Keys}} {
		errs := s.Check(src, false)
		if len(errs) == 0 || !strings.Contains(errs[0].Error(), "result_typo") {
			t.Fatalf("closed underscore prefix accepted unknown key: %v", errs)
		}
	}
}

// 封闭段拒绝没有声明的键时，报错要让人知道怎么改：列出这个段接受的子键；一个键也不声明的保留段写明不接受任何键，
// 不留一个空列表；段声明了 help 时把它附在后面（保留段的 help 写的就是这些键该挪到哪）。help 里的换行并成一行，
// 一条报错不拆成几行。结构体声明与数据声明两种形式报同一句。
func TestClosedSectionRefusalSaysWhatTheSectionTakes(t *testing.T) {
	type cfg struct {
		Limits struct {
			Max int `config:"max"`
		} `config:"demo.limits,closed"`
		Budget struct {
			Max int `config:"max"`
		} `config:"demo.budget,closed" help:"per-step budget"`
		Sealed struct{} `config:"demo.sealed,closed"`
		Old    struct{} `config:"demo.old,closed" help:"moved:\n  write these keys under demo.new"`
	}
	schema := MustOf(cfg{})
	src := source(t, map[string]any{"demo.limits.min": 1, "demo.budget.min": 1, "demo.sealed.x": 1, "demo.old.enabled": true})
	want := []string{
		"config: demo.budget.min is not a known key; demo.budget takes max (per-step budget)",
		"config: demo.limits.min is not a known key; demo.limits takes max",
		"config: demo.old.enabled is not a known key; demo.old takes no keys (moved: write these keys under demo.new)",
		"config: demo.sealed.x is not a known key; demo.sealed takes no keys",
	}
	for name, s := range map[string]Schema{"struct declaration": schema, "data declaration": {Keys: schema.Keys}} {
		var got []string
		for _, err := range s.Check(src, false) {
			got = append(got, err.Error())
		}
		sort.Strings(got)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s:\n got  %q\n want %q", name, got, want)
		}
	}
}

func TestMapSourcePreservesUnderscoreYAMLHierarchy(t *testing.T) {
	src := NewMapSource(map[string]any{"saga": map[string]any{"result_": map[string]any{"wait": 5}}})
	if _, found := src.Get("saga.result_wait"); found {
		t.Fatal("nested YAML silently treated as flattened runtime key")
	}
	if got, found := src.Get("saga.result_.wait"); !found || got != 5 {
		t.Fatalf("runtime YAML path missing: %v %v", got, found)
	}
}

// shared / follows / listen / unique 是跨服务检查读的声明：随键保留下来；只用于字符串键，值是完整的点分键名（listen 另可写 always）。
func TestResourceTagsAreDeclaredOnStringKeys(t *testing.T) {
	type resources struct {
		Stream string `config:"demo.stream" shared:"demo.stream" default:"S"`
		Start  string `config:"demo.start_stream" shared:"demo.stream" follows:"demo.stream"`
		Addr   string `config:"demo.addr" listen:"demo.enabled" default:"127.0.0.1:1"`
		Enable bool   `config:"demo.enabled"`
		Self   string `config:"demo.advertise" unique:"demo.advertise"`
	}
	schema := MustOf(resources{})
	if self, _ := schema.Lookup("demo.advertise"); self.Unique != "demo.advertise" {
		t.Fatalf("unique tag lost: %+v", self)
	}
	start, _ := schema.Lookup("demo.start_stream")
	addr, _ := schema.Lookup("demo.addr")
	if start.Shared != "demo.stream" || start.Follows != "demo.stream" || addr.Listen != "demo.enabled" {
		t.Fatalf("resource tags lost: start %+v addr %+v", start, addr)
	}
	type notString struct {
		Port int `config:"demo.port" listen:"demo.enabled"`
	}
	if _, err := Of(notString{}); err == nil || !strings.Contains(err.Error(), "listen is only for strings") {
		t.Fatalf("listen on an int key = %v", err)
	}
	type relative struct {
		Prefix string `config:"demo.prefix" shared:"prefix"`
	}
	if _, err := Of(relative{}); err == nil || !strings.Contains(err.Error(), "full lowercase dotted key name") {
		t.Fatalf("shared with a relative name = %v", err)
	}
}
