package profilegen

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

const maxLabelLength = 50
const labelPrefix = "agent:"

var identifierPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)

// stageRef は到達性判定で使う agent と工程の組を表す。
type stageRef struct {
	agent string
	stage string
}

type routeValidation struct {
	usedProfiles map[string]bool
	usedStages   map[stageRef]bool
	types        map[string]bool
	selectors    map[string]bool
}

func (c *Config) validate() error {
	if c.Version != 1 {
		return configErrorAt("version", "対応する版は 1 のみ")
	}
	if len(c.Agents) == 0 || len(c.Profiles) == 0 || len(c.Routes) == 0 {
		return configErrorAt("", "agents、profiles、routes にそれぞれ定義が必要")
	}
	for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
		profile := c.Profiles[name]
		if _, ok := c.Agents[profile.Agent]; !ok {
			return configErrorAt("profiles."+name+".agent", "定義済みの agent が必要")
		}
		if len(profile.Args) == 0 {
			return configErrorAt("profiles."+name+".args", "固定 argv が必要")
		}
	}
	used := routeValidation{
		usedProfiles: make(map[string]bool),
		usedStages:   make(map[stageRef]bool),
		types:        make(map[string]bool),
		selectors:    make(map[string]bool),
	}
	for _, stage := range slices.Sorted(maps.Keys(c.Routes)) {
		if err := c.validateRoute(stage, &used); err != nil {
			return err
		}
	}
	return c.validateReachability(used)
}

func (c *Config) validateRoute(stage string, used *routeValidation) error {
	route := c.Routes[stage]
	path := "routes." + stage
	if len(route.Allow) == 0 {
		return configErrorAt(path+".allow", "許可プロファイルが必要")
	}
	if _, ok := route.Allow[route.Default]; !ok {
		return configErrorAt(path+".default", "同じ工程の許可プロファイルが必要")
	}

	if err := used.addSelector(stage); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(route.Allow)) {
		if err := c.validateAllowedProfile(stage, name, used); err != nil {
			return err
		}
	}
	for _, alias := range slices.Sorted(maps.Keys(route.Legacy)) {
		if _, ok := route.Allow[route.Legacy[alias]]; !ok {
			return configErrorAt(path+".legacy."+alias, "同じ工程の許可プロファイルが必要")
		}
		if err := used.addSelector(alias); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) validateAllowedProfile(stage, name string, used *routeValidation) error {
	path := "routes." + stage + ".allow." + name
	profile, ok := c.Profiles[name]
	if !ok {
		return configErrorAt(path, "定義済みのプロファイルが必要")
	}
	if _, ok := c.Agents[profile.Agent].Stages[stage]; !ok {
		return configErrorAt(path, "参照先 agent の工程が未定義")
	}

	jobType := c.Routes[stage].Allow[name]
	if !identifierPattern.MatchString(jobType) {
		return configErrorAt(path, "具体 type の識別子が不正")
	}
	if used.types[jobType] {
		return configErrorAt(path, "具体 type が別の許可組と重複している")
	}
	if err := used.addSelector(stage + "@" + name); err != nil {
		return err
	}
	used.types[jobType] = true
	used.usedProfiles[name] = true
	used.usedStages[stageRef{agent: profile.Agent, stage: stage}] = true
	return nil
}

// addSelector の入力は検証済みの ASCII 識別子または工程@プロファイル。
func (v *routeValidation) addSelector(selector string) error {
	if len(labelPrefix)+len(selector) > maxLabelLength {
		return configErrorAt("routes."+selector, "公開ラベルが 50 ASCII 文字を超える")
	}
	if v.selectors[selector] {
		return configErrorAt("routes."+selector, "selector が重複している")
	}
	v.selectors[selector] = true
	return nil
}

func (c *Config) validateReachability(used routeValidation) error {
	usedAgents := make(map[string]bool)
	for _, name := range slices.Sorted(maps.Keys(c.Profiles)) {
		if !used.usedProfiles[name] {
			return configErrorAt("profiles."+name, "どの工程でも許可されていない")
		}
		usedAgents[c.Profiles[name].Agent] = true
	}
	for _, agent := range slices.Sorted(maps.Keys(c.Agents)) {
		if !usedAgents[agent] {
			return configErrorAt("agents."+agent, "どの許可組からも参照されない")
		}
		if err := c.Agents[agent].validateStages(agent, used.usedStages); err != nil {
			return err
		}
	}
	return nil
}

func (a Agent) validateStages(agent string, used map[stageRef]bool) error {
	for _, name := range slices.Sorted(maps.Keys(a.Stages)) {
		path := "agents." + agent + ".stages." + name
		if !used[stageRef{agent: agent, stage: name}] {
			return configErrorAt(path, "どの許可組からも到達できない")
		}
		stage := a.Stages[name]
		if stage.Executable == "" || strings.ContainsRune(stage.Executable, 0) {
			return configErrorAt(path+".executable", "実行ファイルパスが不正")
		}
		if stage.BaseDir == "" || strings.ContainsRune(stage.BaseDir, 0) {
			return configErrorAt(path+".baseDir", "基準ディレクトリパスが不正")
		}
		if stage.TimeoutSeconds < 1 || stage.TimeoutSeconds > 86400 {
			return configErrorAt(path+".timeoutSeconds", "1 から 86400 の範囲外")
		}
	}
	return nil
}
