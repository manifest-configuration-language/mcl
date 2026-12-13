package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/content"
	"github.com/manifest-configuration-language/mcl/internal/dependency"
	"github.com/manifest-configuration-language/mcl/internal/helmrender"
	"go.yaml.in/yaml/v3"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
)

type staticHelmfile struct {
	Repositories []struct {
		Name string `yaml:"name"`
		URL  string `yaml:"url"`
		OCI  bool   `yaml:"oci"`
	} `yaml:"repositories"`
	Releases []staticRelease `yaml:"releases"`
	Settings map[string]any  `yaml:",inline"`
}

type staticRelease struct {
	Name      string         `yaml:"name"`
	Namespace string         `yaml:"namespace"`
	Chart     string         `yaml:"chart"`
	Version   string         `yaml:"version,omitempty"`
	Values    []any          `yaml:"values,omitempty"`
	Settings  map[string]any `yaml:",inline"`
}

type releaseSource struct {
	Repository string `json:"repository"`
	Chart      string `json:"chart"`
	Version    string `json:"version"`
}

func loadStaticHelmfile(files *projectFilesystem, path string) (*staticHelmfile, error) {
	data, err := files.projectFS.ReadLimitedFile(path, maxYAMLBytes)
	if err != nil {
		return nil, err
	}
	if bytes.Contains(data, []byte("{{")) || strings.HasSuffix(path, ".gotmpl") {
		return nil, errors.New("static Helmfile cannot use Go templates")
	}
	var file staticHelmfile
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("decode static Helmfile: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("expected a single static Helmfile document")
	}
	if len(file.Releases) == 0 {
		return nil, errors.New("helmfile has no releases")
	}
	seen := make(map[string]bool)
	for _, repo := range file.Repositories {
		if repo.Name == "" || repo.URL == "" || seen[repo.Name] {
			return nil, fmt.Errorf("invalid or duplicate Helmfile repository %q", repo.Name)
		}
		seen[repo.Name] = true
	}
	names := make(map[[2]string]bool)
	for _, r := range file.Releases {
		key := [2]string{r.Name, r.Namespace}
		if r.Name == "" || r.Namespace == "" || r.Version == "" || names[key] {
			return nil, fmt.Errorf("invalid or duplicate Helmfile release %q/%q", r.Namespace, r.Name)
		}
		names[key] = true
		for _, field := range []string{"set", "setString", "setTemplate", "secrets", "valuesTemplate", "inherit", "dependencies", "transformers", "strategicMergePatches", "jsonPatches"} {
			if _, ok := r.Settings[field]; ok {
				return nil, fmt.Errorf("unsupported static Helmfile release field %q", field)
			}
		}
	}
	return &file, nil
}

func (file *staticHelmfile) source(r staticRelease) (releaseSource, error) {
	if strings.HasPrefix(r.Chart, "oci://") {
		return releaseSource{Chart: r.Chart, Version: r.Version}, dependency.ValidateOCIChartSource(r.Chart)
	}
	alias, name, found := strings.Cut(r.Chart, "/")
	if found && name != "" && !strings.Contains(name, "/") {
		for _, repo := range file.Repositories {
			if repo.Name == alias {
				if repo.OCI {
					source := "oci://" + strings.TrimSuffix(strings.TrimPrefix(repo.URL, "oci://"), "/") + "/" + name
					return releaseSource{Chart: source, Version: r.Version}, dependency.ValidateOCIChartSource(source)
				}
				return releaseSource{Repository: repo.URL, Chart: name, Version: r.Version}, dependency.ValidateRepositorySource(repo.URL, name, r.Version)
			}
		}
	}
	return releaseSource{}, fmt.Errorf("helmfile release %q has unknown repository/chart %q", r.Name, r.Chart)
}

func releaseValues(files *projectFilesystem, path string, release staticRelease) (map[string]any, error) {
	values := map[string]any{}
	total := 0
	for _, item := range release.Values {
		var data []byte
		var err error
		switch v := item.(type) {
		case string:
			if strings.HasSuffix(v, ".gotmpl") || strings.Contains(v, "://") {
				return nil, errors.New("helmfile requires static local values paths")
			}
			target, resolveErr := files.resolveModuleImport(path, v)
			if resolveErr != nil {
				return nil, resolveErr
			}
			data, err = files.projectFS.ReadLimitedFile(target, int64(maxYAMLBytes-total))
		case map[string]any:
			data, err = yaml.Marshal(v)
		default:
			return nil, errors.New("helmfile values must be a local filename or map")
		}
		if err != nil {
			return nil, err
		}
		total += len(data)
		if total > maxYAMLBytes {
			return nil, errors.New("combined Helmfile values exceed the size limit")
		}
		part, err := loader.LoadValues(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("decode Helmfile values: %w", err)
		}
		values = loader.MergeMaps(values, part)
	}
	return values, nil
}

func helmReleaseFromHelmfile(args []RuntimeValue, state *EvaluationState) (RuntimeValue, error) {
	if len(args) != 3 || args[0].Kind() != String || args[1].Kind() != String || args[2].Kind() != String {
		return RuntimeValue{}, errors.New("helm.releaseFromHelmfile expects file, name and namespace Strings")
	}
	root, source, _ := adapterModuleInputs(state, args...)
	if root == "" || source == "" {
		return RuntimeValue{}, errors.New("helm.releaseFromHelmfile requires file-based evaluation")
	}
	files := projectFilesystemFor(root, []*projectFilesystem{state.Module.filesystem})
	path, err := files.resolveModuleImport(source, args[0].TextValue())
	if err != nil {
		return RuntimeValue{}, err
	}
	file, err := loadStaticHelmfile(files, path)
	if err != nil {
		return RuntimeValue{}, err
	}
	for _, r := range file.Releases {
		if r.Name != args[1].TextValue() || r.Namespace != args[2].TextValue() {
			continue
		}
		src, err := file.source(r)
		if err != nil {
			return RuntimeValue{}, err
		}
		values, err := releaseValues(files, path, r)
		if err != nil {
			return RuntimeValue{}, err
		}
		options := map[string]any{"releaseName": r.Name, "namespace": r.Namespace, "values": values}
		result := map[string]any{"source": src, "options": options}
		if src.Repository == "" {
			result["source"] = src.Chart
			options["version"] = src.Version
		}
		data, err := json.Marshal(result)
		if err != nil {
			return RuntimeValue{}, err
		}
		docs, err := decodeRuntimeYAMLDocuments(data, path, runtimeAllocationBudgetOf(state))
		if err != nil {
			return RuntimeValue{}, err
		}
		if len(docs.List) != 1 {
			return RuntimeValue{}, errors.New("invalid static Helmfile metadata")
		}
		return docs.List[0], nil
	}
	return RuntimeValue{}, fmt.Errorf("helmfile release %q/%q not found", args[2].TextValue(), args[1].TextValue())
}

func (s releaseSource) resolve(lock *dependency.Lock) (string, error) {
	if s.Repository == "" {
		return s.Chart, nil
	}
	return lock.RepositoryChart(s.Repository, s.Chart, s.Version)
}

func helmMapSource(value RuntimeValue) (releaseSource, error) {
	var s releaseSource
	if len(value.Map) != 3 {
		return s, errors.New("helm.render repository source requires repository, chart and version")
	}
	for _, e := range value.Map {
		if e.Value.Kind() != String {
			return s, fmt.Errorf("helm.render source %q must be a String", e.Key)
		}
		switch e.Key {
		case "repository":
			s.Repository = e.Value.TextValue()
		case "chart":
			s.Chart = e.Value.TextValue()
		case "version":
			s.Version = e.Value.TextValue()
		default:
			return s, fmt.Errorf("unknown Helm repository source field %q", e.Key)
		}
	}
	return s, dependency.ValidateRepositorySource(s.Repository, s.Chart, s.Version)
}

// ExportHelmfile materializes a static Helmfile using only already-verified cache data.
// The destination must be empty. The runnable file is written last.
func ExportHelmfile(ctx context.Context, filename, destination string) error {
	if destination == "" {
		return errors.New("export helmfile requires --output-dir")
	}
	name, err := filepath.Abs(filename)
	if err != nil {
		return err
	}
	root, err := discoverProjectRoot(filepath.Dir(name))
	if err != nil {
		return err
	}
	files := newOSProjectFilesystem(root)
	path, err := files.resolveReadPath(name)
	if err != nil {
		return err
	}
	file, err := loadStaticHelmfile(files, path)
	if err != nil {
		return err
	}
	lock, err := dependency.Open(ctx, root, false, dependencyToolchainIdentity())
	if err != nil {
		return err
	}
	if !lock.LockFileRead() {
		return errors.New("export requires mcl.lock; run mcl update and mcl fetch --locked")
	}
	out, err := emptyExportDirectory(destination)
	if err != nil {
		return err
	}
	defer out.Close()
	written := make(map[string]bool)
	for i, r := range file.Releases {
		if err := ctx.Err(); err != nil {
			return err
		}
		src, err := file.source(r)
		if err != nil {
			return err
		}
		uri, err := src.resolve(lock)
		if err != nil {
			return err
		}
		var data []byte
		if src.Repository == "" {
			data, err = lock.LoadOCIChart(uri, r.Version)
		} else {
			data, err = lock.LoadChart(uri)
		}
		if err != nil {
			return err
		}
		chart, err := helmrender.Load(helmrender.LoadRequest{Source: uri, Version: r.Version, ProjectRoot: root, SourcePath: path, Lock: lock, SourceFS: files.files})
		if err != nil {
			return err
		}
		if src.Repository != "" && !chart.MatchesName(src.Chart) {
			return fmt.Errorf("helm repository archive does not contain chart %q", src.Chart)
		}
		archive := content.SHA256(data) + ".tgz"
		if !written[archive] {
			if err := writeExport(out, archive, data); err != nil {
				return err
			}
			written[archive] = true
		}
		values, err := releaseValues(files, path, r)
		if err != nil {
			return err
		}
		// A separate JSON values file preserves numbers and literal Go templates
		// in chart values without exposing them to Helmfile templating.
		valuesName := fmt.Sprintf("values-%d.json", i)
		encoded, err := json.Marshal(values)
		if err != nil {
			return err
		}
		if err := writeExport(out, valuesName, encoded); err != nil {
			return err
		}
		file.Releases[i].Values = []any{"./" + valuesName}
		file.Releases[i].Chart = "./" + archive
		file.Releases[i].Version = ""
	}
	file.Repositories = nil
	data, err := yaml.Marshal(file)
	if err != nil {
		return err
	}
	return writeExport(out, "helmfile.yaml", data)
}

func writeExport(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_EXCL|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}
