package profilegen

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const jobTypeMarker = "{{job_type}}"
const issueMarker = "{{issue_number}}"

type jobFile struct {
	Jobs map[string]job `json:"jobs"`
}

type job struct {
	Executable     string              `json:"executable"`
	BaseDir        string              `json:"baseDir"`
	Args           []string            `json:"args"`
	Parameters     map[string][]string `json:"parameters"`
	EnvAllow       []string            `json:"envAllow"`
	EnvRedact      []string            `json:"envRedact,omitempty"`
	TimeoutSeconds int                 `json:"timeoutSeconds"`
	StdinTemplate  string              `json:"stdinTemplate"`
}

// Project は指定 agent に到達する定義を出力する。配布サンプルのパスは生成ホストで解決しない。
func Project(configPath, agent string) ([]byte, error) {
	config, err := LoadConfig(configPath)
	if err != nil {
		return nil, err
	}
	if _, ok := config.Agents[agent]; !ok {
		return nil, configErrorAt("agent", "定義済みの agent が必要")
	}
	return config.renderJobs(agent)
}

func (c *Config) renderJobs(agent string) ([]byte, error) {
	jobs := make(map[string]job)
	for _, stage := range slices.Sorted(maps.Keys(c.Routes)) {
		allow := c.Routes[stage].Allow
		for _, name := range slices.Sorted(maps.Keys(allow)) {
			profile := c.Profiles[name]
			if agent != "" && profile.Agent != agent {
				continue
			}
			jobType := allow[name]
			def, err := renderJob(c.Agents[profile.Agent].Stages[stage], profile, jobType)
			if err != nil {
				return nil, err
			}
			jobs[jobType] = def
		}
	}
	// encoding/json は jobs のキーを辞書順に出力する。
	data, err := json.MarshalIndent(jobFile{Jobs: jobs}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("jobs.json を生成できない: %w", err)
	}
	return append(data, '\n'), nil
}

func renderJob(stage Stage, profile Profile, jobType string) (job, error) {
	if strings.Count(stage.StdinTemplate, issueMarker) != 1 {
		return job{}, configErrorAt(jobType+".stdinTemplate", "issue_number の参照は 1 個必要")
	}
	return job{
		Executable:     stage.Executable,
		BaseDir:        stage.BaseDir,
		Args:           slices.Concat(stage.ArgsBefore, profile.Args, stage.ArgsAfter),
		Parameters:     map[string][]string{"issue_number": nil},
		EnvAllow:       stage.EnvAllow,
		EnvRedact:      stage.EnvRedact,
		TimeoutSeconds: stage.TimeoutSeconds,
		StdinTemplate:  strings.ReplaceAll(stage.StdinTemplate, jobTypeMarker, jobType),
	}, nil
}

func (c *Config) renderRoutes() []byte {
	selectors := make(map[string]string)
	for stage, route := range c.Routes {
		selectors[stage] = route.Allow[route.Default]
		for profile, jobType := range route.Allow {
			selectors[stage+"@"+profile] = jobType
		}
		for alias, profile := range route.Legacy {
			selectors[alias] = route.Allow[profile]
		}
	}
	var out strings.Builder
	for _, selector := range slices.Sorted(maps.Keys(selectors)) {
		out.WriteString(selector)
		out.WriteByte('\t')
		out.WriteString(selectors[selector])
		out.WriteByte('\n')
	}
	return []byte(out.String())
}
