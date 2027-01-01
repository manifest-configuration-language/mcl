package engine

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/gobwas/glob"
	"github.com/manifest-configuration-language/mcl/internal/k8sschema"
	"go.yaml.in/yaml/v3"
)

const (
	steadyGroup    = "steady"
	bootstrapGroup = "bootstrap"
	entryScope     = "entry"
	variantScope   = "variant"
)

type projectSettings struct {
	Kind               string               `toml:"kind"`
	KubernetesVersions map[string]string    `toml:"kubernetes_versions"`
	Entries            []projectDeclaration `toml:"entries"`
}
type projectDeclaration struct {
	Glob             string         `toml:"glob"`
	Inventory        string         `toml:"inventory"`
	VariantsPath     string         `toml:"variants_path"`
	VariantParameter string         `toml:"variant_parameter"`
	NamespacePath    string         `toml:"namespace_path"`
	Namespace        string         `toml:"namespace"`
	Parameters       map[string]any `toml:"parameters"`
	Variant          string         `toml:"variant"`
	Group            string         `toml:"group"`
	matcher          glob.Glob
}
type projectValidation struct {
	ExternalResources []projectExternalResource `toml:"external_resources"`
	ExternalCRDs      []projectExternalCRD      `toml:"external_crds"`
	Rules             []projectRule             `toml:"rules"`
}
type projectExternalCRD struct {
	APIVersion string `toml:"api_version"`
	Kind       string `toml:"kind"`
	Scope      string `toml:"scope"`
	Plural     string `toml:"plural"`
	Reason     string `toml:"reason"`
}
type projectExternalResource struct {
	Variant    string `toml:"variant"`
	APIVersion string `toml:"api_version"`
	Kind       string `toml:"kind"`
	Namespace  string `toml:"namespace"`
	Name       string `toml:"name"`
	Reason     string `toml:"reason"`
}
type projectRule struct {
	Module string `toml:"module"`
	Rule   string `toml:"rule"`
	Scope  string `toml:"scope"`
}

// ProjectEntry is a single target. Paths are slash-separated and relative to the
// project root; Parameters contains the exact JSON inputs used by Evaluate.
type ProjectEntry struct {
	Path              string                    `json:"path"`
	Variant           string                    `json:"variant"`
	Group             string                    `json:"group"`
	Namespace         string                    `json:"namespace,omitempty"`
	Inventory         string                    `json:"inventory,omitempty"`
	Parameters        map[string]jsontext.Value `json:"parameters"`
	KubernetesVersion string                    `json:"kubernetesVersion,omitempty"`
}

func validTargetName(name string) bool {
	return name != "" && name != "_default" && fs.ValidPath(name) && !strings.ContainsAny(name, "/\\:*?[]\x00") && !strings.HasPrefix(name, ".")
}

func (c *projectConfig) validate() error {
	if c.Project.Kind != "" && c.Project.Kind != "kubernetes" {
		return fmt.Errorf("unknown project kind %q", c.Project.Kind)
	}
	for variant, version := range c.Project.KubernetesVersions {
		if !validTargetName(variant) || version == "" {
			return fmt.Errorf("invalid Kubernetes version assignment for variant %q", variant)
		}
		if _, err := k8sschema.NormalizeKubernetesVersion(version); err != nil {
			return err
		}
	}
	for i := range c.Project.Entries {
		d := &c.Project.Entries[i]
		if d.Glob != "." && (!validProjectPath(d.Glob) || strings.ContainsAny(d.Glob, ":\\")) {
			return fmt.Errorf("invalid project entry glob %q", d.Glob)
		}
		pattern := strings.ReplaceAll(d.Glob, "**/", "{,**/}")
		matcher, err := glob.Compile(pattern, '/')
		if err != nil {
			return fmt.Errorf("project entry glob %q: %w", d.Glob, err)
		}
		d.matcher = matcher
		if d.Group == "" {
			d.Group = steadyGroup
		}
		if d.Group != steadyGroup && d.Group != bootstrapGroup {
			return fmt.Errorf("invalid project group %q", d.Group)
		}
		if d.Inventory == "" {
			if d.VariantsPath != "" || d.VariantParameter != "" || d.NamespacePath != "" {
				return fmt.Errorf("entry %q: inventory is required for inventory paths", d.Glob)
			}
			if d.Variant != "" && !validTargetName(d.Variant) {
				return fmt.Errorf("invalid variant %q", d.Variant)
			}
		} else {
			if !validProjectPath(d.Inventory) || strings.ContainsAny(d.Inventory, ":\\") || d.Variant != "" || d.VariantsPath == "" || d.VariantParameter == "" || (d.Namespace != "" && d.NamespacePath != "") {
				return fmt.Errorf("invalid inventory declaration for %q: use variants_path and variant_parameter without static variant", d.Glob)
			}
		}
	}
	for _, r := range c.Validation.ExternalResources {
		_, version, grouped := strings.Cut(r.APIVersion, "/")
		if !grouped {
			version = r.APIVersion
		}
		if !validKubernetesAPIVersion(version) || r.Kind == "" || r.Name == "" || strings.TrimSpace(r.Reason) == "" || strings.ContainsAny(r.Variant+r.APIVersion+r.Kind+r.Namespace+r.Name, "*?[]") {
			return fmt.Errorf("invalid external resource %s/%s: require an exact identity and reason", r.Kind, r.Name)
		}
	}
	externalCRDs := make(map[customResourceDefinitionKey]struct{}, len(c.Validation.ExternalCRDs))
	for _, crd := range c.Validation.ExternalCRDs {
		group, version, grouped := strings.Cut(crd.APIVersion, "/")
		if !grouped || group == "" || version == "" || strings.Contains(version, "/") || !validKubernetesAPIVersion(version) || crd.Kind == "" || strings.TrimSpace(crd.Reason) == "" {
			return fmt.Errorf("invalid external CRD %s/%s: require a grouped API version, kind and reason", crd.APIVersion, crd.Kind)
		}
		descriptor := KubernetesResourceDescriptor{APIGroup: group, Kind: crd.Kind, ResourceName: crd.Plural, Scope: KubernetesResourceScope(crd.Scope)}
		if _, _, err := kubernetesResourceDescriptorFromPublic(descriptor); err != nil {
			return fmt.Errorf("invalid external CRD %s/%s: %w", crd.APIVersion, crd.Kind, err)
		}
		key := customResourceDefinitionKey{group: group, version: version, kind: crd.Kind}
		if _, duplicate := externalCRDs[key]; duplicate {
			return fmt.Errorf("duplicate external CRD %s/%s", crd.APIVersion, crd.Kind)
		}
		externalCRDs[key] = struct{}{}
	}
	for _, r := range c.Validation.Rules {
		if !validProjectPath(r.Module) || !strings.HasSuffix(r.Module, ".mcl") || r.Rule == "" || (r.Scope != entryScope && r.Scope != variantScope) {
			return fmt.Errorf("invalid rule %q: expected a project-relative module, rule and entry or variant scope", r.Rule)
		}
	}
	return nil
}

// ProjectRoot resolves an explicit project directory, or discovers the closest
// enclosing mcl.toml when no directory is supplied.
func ProjectRoot(dir string) (string, error) {
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		dir, err = discoverProjectRoot(wd)
		if err != nil {
			return "", err
		}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	config := filepath.Join(root, projectConfigFileName)
	info, err := os.Lstat(config)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s must be a regular file", config)
	}
	return root, nil
}

// ProjectEntries lists project targets without parsing MCL source or fetching dependencies.
func ProjectEntries(dir string) ([]ProjectEntry, error) {
	root, err := ProjectRoot(dir)
	if err != nil {
		return nil, err
	}
	files := newOSProjectFilesystem(root)
	config, err := readProjectConfig(files)
	if err != nil {
		return nil, err
	}
	return config.entries(files)
}

func (c *projectConfig) entries(files *projectFilesystem) ([]ProjectEntry, error) {
	all := []ProjectEntry{}
	if len(c.Project.Entries) == 0 {
		return all, nil
	}
	matches := make([]int, len(c.Project.Entries))
	err := filepath.WalkDir(files.root, func(filename string, item fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if item.IsDir() {
			if filename != files.root && strings.HasPrefix(item.Name(), ".") {
				return filepath.SkipDir
			}
			rel := "."
			if filename != files.root {
				rel, err = files.relativePath(filename)
				if err != nil {
					return err
				}
			}
			for i, d := range c.Project.Entries {
				if !d.matcher.Match(rel) {
					continue
				}
				mclFiles, err := files.listMCLFiles(filename, nil)
				if err != nil {
					return fmt.Errorf("entry %q: %w", rel, err)
				}
				if len(mclFiles) == 0 {
					continue
				}
				root, err := discoverProjectRoot(filename)
				if err != nil {
					return err
				}
				if root != files.root {
					return fmt.Errorf("entry %q belongs to nested project %q", rel, root)
				}
				matches[i]++
				entries, err := c.expand(files, d, rel, true)
				if err != nil {
					return fmt.Errorf("entry %q: %w", rel, err)
				}
				if len(all)+len(entries) > maxProjectMCLFiles {
					return fmt.Errorf("too many project targets (limit %d)", maxProjectMCLFiles)
				}
				all = append(all, entries...)
			}
			return nil
		}
		rel, err := files.relativePath(filename)
		if err != nil {
			return err
		}
		for i, d := range c.Project.Entries {
			if !d.matcher.Match(rel) {
				continue
			}
			if !strings.HasSuffix(rel, ".mcl") || !item.Type().IsRegular() {
				return fmt.Errorf("entry %q must be a directory or regular MCL source, not a symbolic link", rel)
			}
			root, err := discoverProjectRoot(filepath.Dir(filename))
			if err != nil {
				return err
			}
			if root != files.root {
				return fmt.Errorf("entry %q belongs to nested project %q", rel, root)
			}
			matches[i]++
			entries, err := c.expand(files, d, rel, false)
			if err != nil {
				return fmt.Errorf("entry %q: %w", rel, err)
			}
			if len(all)+len(entries) > maxProjectMCLFiles {
				return fmt.Errorf("too many project targets (limit %d)", maxProjectMCLFiles)
			}
			all = append(all, entries...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i, n := range matches {
		if n == 0 {
			return nil, fmt.Errorf("project glob %q has no matches", c.Project.Entries[i].Glob)
		}
	}
	slices.SortFunc(all, func(a, b ProjectEntry) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.Variant, b.Variant))
	})
	for i, e := range all {
		if i != 0 && all[i-1].Path == e.Path && all[i-1].Variant == e.Variant {
			return nil, fmt.Errorf("duplicate project target %q variant %q", e.Path, e.Variant)
		}
	}
	return all, nil
}

func (c *projectConfig) expand(files *projectFilesystem, d projectDeclaration, rel string, isDir bool) ([]ProjectEntry, error) {
	namespace := d.Namespace
	inventory := ""
	variants := map[string]any{d.Variant: map[string]any{}}
	if d.Inventory != "" {
		baseDir := rel
		if !isDir {
			baseDir = path.Dir(rel)
		}
		inventory = path.Join(baseDir, d.Inventory)
		obj, err := loadProjectInventory(files, inventory)
		if err != nil {
			return nil, fmt.Errorf("inventory %q: %w", inventory, err)
		}
		var ok bool
		variants, ok = inventoryValue(obj, d.VariantsPath).(map[string]any)
		if !ok || len(variants) == 0 {
			return nil, fmt.Errorf("inventory %q path %q must be a nonempty object", inventory, d.VariantsPath)
		}
		if d.NamespacePath != "" {
			namespace, ok = inventoryValue(obj, d.NamespacePath).(string)
			if !ok || namespace == "" {
				return nil, fmt.Errorf("inventory %q path %q must be a nonempty namespace", inventory, d.NamespacePath)
			}
		}
	}
	targets := make([]ProjectEntry, 0, len(variants))
	for _, variant := range slices.Sorted(maps.Keys(variants)) {
		if d.Inventory != "" && !validTargetName(variant) {
			return nil, fmt.Errorf("invalid inventory variant %q", variant)
		}
		entries, ok := variants[variant].(map[string]any)
		if !ok || entries == nil {
			return nil, fmt.Errorf("variant %q must be an object", variant)
		}
		params := map[string]jsontext.Value{}
		add := func(key string, value any) error {
			if _, ok := params[key]; ok {
				return fmt.Errorf("parameter %q provided twice for variant %q", key, variant)
			}
			body, err := json.Marshal(value, json.Deterministic(true))
			if err != nil {
				return err
			}
			params[key] = body
			return nil
		}
		if d.VariantParameter != "" {
			if err := add(d.VariantParameter, variant); err != nil {
				return nil, err
			}
		}
		for _, set := range []map[string]any{d.Parameters, entries} {
			for k, v := range set {
				if err := add(k, v); err != nil {
					return nil, err
				}
			}
		}
		version := c.Project.KubernetesVersions[variant]
		if len(c.Project.KubernetesVersions) > 0 && version == "" {
			return nil, fmt.Errorf("missing Kubernetes version for variant %q", variant)
		}
		targets = append(targets, ProjectEntry{Path: rel, Inventory: inventory, Namespace: namespace, Group: d.Group, Variant: variant, Parameters: params, KubernetesVersion: version})
	}
	return targets, nil
}

func loadProjectInventory(files *projectFilesystem, name string) (map[string]any, error) {
	data, err := files.readLimitedFile(filepath.Join(files.root, filepath.FromSlash(name)))
	if err != nil {
		return nil, err
	}
	var obj map[string]any
	switch path.Ext(name) {
	case ".json":
		err = json.Unmarshal(data, &obj)
	case ".yaml", ".yml":
		err = yaml.Unmarshal(data, &obj)
	case ".toml":
		_, err = toml.Decode(string(data), &obj)
	default:
		return nil, errors.New("expected JSON, YAML or TOML")
	}
	if err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("expected an object")
	}
	return obj, nil
}

func inventoryValue(obj map[string]any, key string) any {
	var current any = obj
	for _, part := range strings.Split(key, ".") {
		m, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = m[part]
	}
	return current
}

// ProjectEntryFor expands only a single application's inventory. A legacy
// project has no declarations and returns (nil, nil); a declared project must
// select exactly one matching target. Other glob paths need not be present in
// an Argo CD manifest-generation tarball.
func ProjectEntryFor(directory, relativePath, variant string) (*ProjectEntry, error) {
	root, err := ProjectRoot(directory)
	if err != nil {
		return nil, err
	}
	files := newOSProjectFilesystem(root)
	config, err := readProjectConfig(files)
	if err != nil || len(config.Project.Entries) == 0 {
		return nil, err
	}
	if relativePath == "" {
		relativePath = "."
	}
	if relativePath != "." && (!validProjectPath(relativePath) || strings.ContainsAny(relativePath, ":\\")) {
		return nil, fmt.Errorf("invalid project entry path %q", relativePath)
	}
	if relativePath != "." {
		for _, segment := range strings.Split(relativePath, "/") {
			if segment != "." && strings.HasPrefix(segment, ".") {
				return nil, fmt.Errorf("hidden project entry directory %q", segment)
			}
		}
	}
	filename := root
	if relativePath != "." {
		filename = filepath.Join(root, filepath.FromSlash(relativePath))
	}
	resolved, err := filepath.EvalSymlinks(filename)
	if err != nil {
		return nil, err
	}
	if resolved != filename {
		return nil, fmt.Errorf("project entry %q must not be a symbolic link", relativePath)
	}
	info, err := os.Lstat(filename)
	if err != nil {
		return nil, err
	}
	isDir := info.IsDir()
	if isDir {
		mclFiles, err := files.listMCLFiles(filename, nil)
		if err != nil {
			return nil, fmt.Errorf("project entry %q: %w", relativePath, err)
		}
		if len(mclFiles) == 0 {
			return nil, fmt.Errorf("project entry %q contains no .mcl files", relativePath)
		}
	} else if !info.Mode().IsRegular() || !strings.HasSuffix(relativePath, ".mcl") {
		return nil, fmt.Errorf("project entry %q must be a directory or regular .mcl file", relativePath)
	}
	rootCheckDir := filename
	if !isDir {
		rootCheckDir = filepath.Dir(filename)
	}
	nearest, err := discoverProjectRoot(rootCheckDir)
	if err != nil {
		return nil, err
	}
	if nearest != root {
		return nil, fmt.Errorf("project entry %q belongs to nested project %q", relativePath, nearest)
	}
	var target *ProjectEntry
	for _, d := range config.Project.Entries {
		if !d.matcher.Match(relativePath) {
			continue
		}
		entries, err := config.expand(files, d, relativePath, isDir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.Variant != variant {
				continue
			}
			if target != nil {
				return nil, fmt.Errorf("duplicate project target %q variant %q", relativePath, variant)
			}
			target = &entry
		}
	}
	if target == nil {
		return nil, fmt.Errorf("undeclared project target %q variant %q", relativePath, variant)
	}
	return target, nil
}

// DocumentTargets returns the variants declared for an open editor buffer.
// Unlike a CLI file render, the buffer itself may not yet exist on disk.
// Imports and legacy files need one evaluation with no implicit parameters.
func DocumentTargets(input FileInput) ([]ProjectEntry, error) {
	target, err := prepareFileEvaluationTarget(input, EvaluationOptions{}, false)
	if err != nil {
		return nil, err
	}
	config, err := readProjectConfig(target.files)
	if err != nil {
		return nil, err
	}
	relative, err := target.files.relativePath(target.entry)
	if err != nil {
		return nil, err
	}
	var entries []ProjectEntry
	for _, d := range config.Project.Entries {
		if d.matcher.Match(relative) {
			targets, err := config.expand(target.files, d, relative, target.isDir)
			if err != nil {
				return nil, err
			}
			entries = append(entries, targets...)
			continue
		}
		if !target.isDir {
			parent := path.Dir(relative)
			if d.matcher.Match(parent) {
				targets, err := config.expand(target.files, d, parent, true)
				if err != nil {
					return nil, err
				}
				entries = append(entries, targets...)
			}
		}
	}
	if len(entries) == 0 && !target.isDir {
		entries, err = findAncestorIncludeEntries(target.files, config, relative, input.Overlays)
		if err != nil {
			return nil, err
		}
	}
	if len(entries) == 0 {
		return []ProjectEntry{{Path: relative}}, nil
	}
	slices.SortFunc(entries, func(a, b ProjectEntry) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.Variant, b.Variant))
	})
	for i := 1; i < len(entries); i++ {
		if entries[i-1].Path == entries[i].Path && entries[i-1].Variant == entries[i].Variant {
			return nil, fmt.Errorf("duplicate project target %q variant %q", entries[i].Path, entries[i].Variant)
		}
	}
	return entries, nil
}

func findAncestorIncludeEntries(files *projectFilesystem, config *projectConfig, relative string, overlays map[string]string) ([]ProjectEntry, error) {
	relativeDir := path.Dir(relative)
	var entries []ProjectEntry
	for ancestor := path.Dir(relativeDir); ancestor != "." && ancestor != "/" && ancestor != ""; ancestor = path.Dir(ancestor) {
		var matched []ProjectEntry
		for _, d := range config.Project.Entries {
			if !d.matcher.Match(ancestor) {
				continue
			}
			includesTarget, err := directoryIncludesPath(files, ancestor, relative, relativeDir, overlays)
			if err != nil {
				return nil, err
			}
			if !includesTarget {
				continue
			}
			targets, err := config.expand(files, d, ancestor, true)
			if err != nil {
				return nil, err
			}
			matched = append(matched, targets...)
		}
		if len(matched) > 0 {
			entries = append(entries, matched...)
			break
		}
	}
	return entries, nil
}

func directoryIncludesPath(files *projectFilesystem, dir, targetFile, targetDir string, overlays map[string]string) (bool, error) {
	absDir := filepath.Join(files.projectFS.Root(), filepath.FromSlash(dir))
	mclFiles, err := files.listMCLFiles(absDir, overlays)
	if err != nil {
		// 存在しないディレクトリ等はinclude元探索の対象外として扱う。
		return false, nil //nolint:nilerr
	}
	for _, candidate := range mclFiles {
		source, err := files.readLimitedFile(candidate)
		if err != nil {
			continue
		}
		module, err := ParseAST(string(source))
		if err != nil {
			continue
		}
		for _, node := range module.Nodes {
			decl, ok := node.(*ImportDeclaration)
			if !ok || !decl.Include || strings.HasPrefix(decl.ModulePath, "std:") {
				continue
			}
			resolved, err := files.resolveModuleImport(candidate, decl.ModulePath)
			if err != nil {
				continue
			}
			resolvedRel, err := files.relativePath(resolved)
			if err != nil {
				continue
			}
			if resolvedRel == targetFile || resolvedRel == targetDir {
				return true, nil
			}
		}
	}
	return false, nil
}
