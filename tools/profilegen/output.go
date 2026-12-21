package profilegen

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"

	"github.com/crelua/agent-runner/internal/jobdef"
)

const jobsFileName = "jobs.json"
const routesFileName = "routes.tsv"

type candidate struct {
	jobs   []byte
	routes []byte
}

// Generate はジョブ定義と認可表を検証し、新規ディレクトリに同時に確定する。
func Generate(configPath, dir string) error {
	files, err := buildCandidate(configPath)
	if err != nil {
		return err
	}
	return files.publish(filepath.Clean(dir))
}

// Check は新たに生成したペアと指定ディレクトリのファイルをバイト単位で照合する。
func Check(configPath, dir string) error {
	files, err := buildCandidate(configPath)
	if err != nil {
		return err
	}
	if err := compareFile(filepath.Join(dir, jobsFileName), jobsFileName, files.jobs); err != nil {
		return err
	}
	return compareFile(filepath.Join(dir, routesFileName), routesFileName, files.routes)
}

// CheckProjection は指定 agent の配布サンプルを再生成した内容と照合する。
func CheckProjection(configPath, agent, path string) error {
	data, err := Project(configPath, agent)
	if err != nil {
		return err
	}
	return compareFile(path, jobsFileName, data)
}

func buildCandidate(configPath string) (candidate, error) {
	config, err := LoadConfig(configPath)
	if err != nil {
		return candidate{}, err
	}
	jobs, err := config.renderJobs("")
	if err != nil {
		return candidate{}, err
	}
	if _, err := jobdef.Parse(jobs); err != nil {
		return candidate{}, err
	}
	return candidate{jobs: jobs, routes: config.renderRoutes()}, nil
}

func (c candidate) publish(dir string) (publishErr error) {
	// 出力先の親は管理者が保護する。既存の通常ファイルやシンボリックリンクも拒否する。
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		return errors.New("出力先に新規ディレクトリを確保できない")
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".profilegen-")
	if err != nil {
		return errors.New("候補の一時ディレクトリを作成できない")
	}
	defer func() {
		if publishErr != nil {
			if err := os.RemoveAll(tmp); err != nil {
				publishErr = errors.Join(publishErr, errors.New("候補の一時ディレクトリを削除できない"))
			}
		}
	}()
	if err := os.WriteFile(filepath.Join(tmp, jobsFileName), c.jobs, 0o600); err != nil {
		return errors.New("jobs.json を書き込めない")
	}
	if err := os.WriteFile(filepath.Join(tmp, routesFileName), c.routes, 0o600); err != nil {
		return errors.New("routes.tsv を書き込めない")
	}

	// 同一の親で完成したペアを一度に公開する。並行生成で既に確定した非空ディレクトリは
	// OS が置換を拒否する。
	if err := os.Rename(tmp, dir); err != nil {
		return errors.New("候補を確定できない")
	}
	return nil
}

func compareFile(path, name string, want []byte) error {
	got, err := os.ReadFile(path)
	if err != nil {
		return errors.New(name + " を読み込めない")
	}
	if !bytes.Equal(got, want) {
		return errors.New(name + " が再生成結果と一致しない")
	}
	return nil
}
