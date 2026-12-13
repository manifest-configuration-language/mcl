package engine

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

const (
	gatewayGroup       = "gateway.networking.k8s.io"
	rbacGroup          = "rbac.authorization.k8s.io"
	serviceKind        = "Service"
	serviceAccountKind = "ServiceAccount"
	namespaceKind      = "Namespace"
)

type resourceKey struct{ group, kind, namespace, name string }

func (r resourceKey) String() string {
	group := r.group
	if group == "" {
		group = "core"
	}
	ns := r.namespace
	if ns == "" {
		ns = "_cluster"
	}
	return strings.Join([]string{group, r.kind, ns, r.name}, "/")
}

type projectResource struct {
	key      resourceKey
	entry    ProjectEntry
	artifact Artifact
	index    int
}
type projectResourceSet map[resourceKey]projectResource

func fieldAt(v Value, path ...string) Value {
	for _, part := range path {
		v, _ = mapValue(nodeContents(v), part)
	}
	return nodeContents(v)
}

func resourceLocation(r projectResource) string {
	v := r.artifact.Value
	if v.SourcePath == "" {
		return r.entry.Path
	}
	return fmt.Sprintf("%s (%s:%d)", r.entry.Path, v.SourcePath, v.Span.Start)
}

func indexProjectResources(results []ProjectResult) (map[projectScope]projectResourceSet, error) {
	groups := map[projectScope]projectResourceSet{}
	var issues []error
	for i, res := range results {
		e := res.Entry
		if groups[e.scope()] == nil {
			groups[e.scope()] = projectResourceSet{}
		}
		group := groups[e.scope()]
		resolver, err := NewKubernetesResourceIdentityResolver(res.Bundle)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Path, err)
		}
		for _, artifact := range res.Bundle.Artifacts {
			v := nodeContents(artifact.Value)
			api := fieldAt(v, "apiVersion").Text
			kind := fieldAt(v, "kind").Text
			name := fieldAt(v, "metadata", "name").Text
			if api == "" || kind == "" || name == "" {
				continue
			}
			id, err := resolver.Resolve(api, kind, fieldAt(v, "metadata", "namespace").Text, name, e.Namespace)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", e.Path, err)
			}
			key := resourceKey{id.APIGroup, id.Kind, id.Namespace, id.Name}
			resource := projectResource{key: key, entry: e, artifact: artifact, index: i}
			if previous, exists := group[key]; exists {
				if previous.index != i {
					issues = append(issues, fmt.Errorf("duplicate resource %s in variant %q group %q: %s and %s", key, e.Variant, e.Group, resourceLocation(previous), resourceLocation(resource)))
				}
				// Lifecycle overlap inside an entry was already validated by its output plan.
				if len(artifact.Lifecycle.Events) > 0 && !slices.Contains(artifact.Lifecycle.Events, "main") {
					continue
				}
			}
			group[key] = resource
		}
	}
	return groups, errors.Join(issues...)
}

func (c *projectConfig) checkResources(results []ProjectResult) error {
	groups, err := indexProjectResources(results)
	if err != nil {
		return err
	}
	external := map[string]map[resourceKey]bool{}
	for _, resource := range c.Validation.ExternalResources {
		if external[resource.Variant] == nil {
			external[resource.Variant] = map[resourceKey]bool{}
		}
		external[resource.Variant][resourceKey{projectGroup(resource.APIVersion), resource.Kind, resource.Namespace, resource.Name}] = true
	}
	var issues []error
	for scope, resources := range groups {
		hasNamespaces := false
		for k := range resources {
			if k.group == "" && k.kind == namespaceKind {
				hasNamespaces = true
				break
			}
		}
		if hasNamespaces && scope.group == steadyGroup {
			for _, res := range results {
				e := res.Entry
				if e.scope() != scope || e.Namespace == "" || isSystemNamespace(e.Namespace) {
					continue
				}
				key := resourceKey{kind: namespaceKind, name: e.Namespace}
				if _, ok := resources[key]; !ok && !external[scope.variant][key] {
					issues = append(issues, fmt.Errorf("%s (%s): destination namespace %q is missing from the namespace inventory", e.Path, e.Variant, e.Namespace))
				}
			}
		}
		for _, resource := range resources {
			for _, ref := range resource.references() {
				if ref.key.name == "" {
					continue
				}
				target, found := resources[ref.key]
				if !found {
					if external[scope.variant][ref.key] {
						if ref.port != "" {
							results[resource.index].Warnings = append(results[resource.index].Warnings, fmt.Sprintf("external resource %s: cannot statically verify port %s", ref.key, ref.port))
						}
					} else if !builtinReference(ref.key) {
						issues = append(issues, fmt.Errorf("%s (%s): %s %s references missing %s", resource.entry.Path, scope.variant, resource.key, ref.path, ref.key))
					}
				}
				if found && ref.port != "" && ref.key.kind == serviceKind && ref.key.group == "" {
					ports := fieldAt(target.artifact.Value, "spec", "ports").List
					if !slices.ContainsFunc(ports, func(port Value) bool { return fieldAt(port, "port").Text == ref.port }) {
						issues = append(issues, fmt.Errorf("%s (%s): %s missing Service port %s on %s", resource.entry.Path, scope.variant, resource.key, ref.port, ref.key))
					}
				}
				if ref.key.namespace != resource.key.namespace && ref.key.namespace != "" {
					if ref.path == "backendRefs" && !resources.grants(resource.key, ref.key) {
						issues = append(issues, fmt.Errorf("%s (%s): %s needs a ReferenceGrant to use %s", resource.entry.Path, scope.variant, resource.key, ref.key))
					}
					if ref.path == "parentRefs" && found && !resources.gatewayAccepts(resource.key, target, ref) {
						issues = append(issues, fmt.Errorf("%s (%s): parent %s does not permit route %s", resource.entry.Path, scope.variant, ref.key, resource.key))
					}
				}
			}
		}
	}
	slices.SortFunc(issues, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return errors.Join(issues...)
}

func isSystemNamespace(ns string) bool {
	switch ns {
	case "default", "kube-node-lease", "kube-public", "kube-system":
		return true
	}
	return false
}

func builtinReference(key resourceKey) bool {
	if key.group == "" && key.kind == serviceAccountKind && key.name == "default" {
		return true
	}
	if key.group == rbacGroup && key.kind == "ClusterRole" {
		switch key.name {
		case "admin", "edit", "view", "cluster-admin", "system:auth-delegator", "system:node-proxier", "system:node-bootstrapper", "system:kube-dns", "system:aggregate-to-view", "system:aggregate-to-admin", "system:aggregate-to-edit":
			return true
		}
	}
	return key.group == rbacGroup && key.kind == "Role" && key.namespace == "kube-system" && key.name == "extension-apiserver-authentication-reader"
}

type projectReference struct {
	path          string
	key           resourceKey
	port, section string
}

func (r projectResource) references() []projectReference {
	var refs []projectReference
	spec := fieldAt(r.artifact.Value, "spec")
	ns := r.key.namespace
	add := func(path, group, kind, namespace, name string) {
		if name != "" {
			refs = append(refs, projectReference{path: path, key: resourceKey{group, kind, namespace, name}})
		}
	}
	serviceAccount := func(pod Value) {
		add("serviceAccountName", "", serviceAccountKind, ns, fieldAt(pod, "serviceAccountName").Text)
	}
	switch r.key.group + "/" + r.key.kind {
	case "/PersistentVolumeClaim":
		add("storageClassName", "storage.k8s.io", "StorageClass", "", fieldAt(spec, "storageClassName").Text)
		add("volumeName", "", "PersistentVolume", "", fieldAt(spec, "volumeName").Text)
	case "/Pod":
		serviceAccount(spec)
	case "apps/Deployment", "apps/StatefulSet", "apps/DaemonSet", "apps/ReplicaSet", "batch/Job", "/ReplicationController":
		serviceAccount(fieldAt(spec, "template", "spec"))
	case "batch/CronJob":
		serviceAccount(fieldAt(spec, "jobTemplate", "spec", "template", "spec"))
	case rbacGroup + "/RoleBinding", rbacGroup + "/ClusterRoleBinding":
		role := fieldAt(r.artifact.Value, "roleRef")
		kind := fieldAt(role, "kind").Text
		targetNS := ns
		if kind == "ClusterRole" {
			targetNS = ""
		}
		add("roleRef", rbacGroup, kind, targetNS, fieldAt(role, "name").Text)
		for _, subject := range fieldAt(r.artifact.Value, "subjects").List {
			if fieldAt(subject, "kind").Text == serviceAccountKind {
				add("subjects", "", serviceAccountKind, firstText(subject, "namespace", ns), fieldAt(subject, "name").Text)
			}
		}
	case gatewayGroup + "/HTTPRoute", gatewayGroup + "/GRPCRoute":
		for _, parent := range fieldAt(spec, "parentRefs").List {
			if firstText(parent, "kind", "Gateway") != "Gateway" || firstText(parent, "group", gatewayGroup) != gatewayGroup {
				continue
			}
			refs = append(refs, projectReference{path: "parentRefs", key: resourceKey{gatewayGroup, "Gateway", firstText(parent, "namespace", ns), fieldAt(parent, "name").Text}, section: fieldAt(parent, "sectionName").Text, port: fieldAt(parent, "port").Text})
		}
		for _, rule := range fieldAt(spec, "rules").List {
			for _, backend := range fieldAt(rule, "backendRefs").List {
				refs = append(refs, projectReference{path: "backendRefs", key: resourceKey{fieldAt(backend, "group").Text, firstText(backend, "kind", serviceKind), firstText(backend, "namespace", ns), fieldAt(backend, "name").Text}, port: fieldAt(backend, "port").Text})
			}
		}
	case "external-secrets.io/ExternalSecret":
		store := fieldAt(spec, "secretStoreRef")
		kind := firstText(store, "kind", "SecretStore")
		if kind == "ClusterSecretStore" {
			ns = ""
		}
		add("secretStoreRef", "external-secrets.io", kind, ns, fieldAt(store, "name").Text)
	}
	if r.key.group == "gateway.envoyproxy.io" || r.key.group == gatewayGroup {
		targets := slices.Clone(fieldAt(spec, "targetRefs").List)
		if ref := fieldAt(spec, "targetRef"); ref.Kind == Map {
			targets = append(targets, ref)
		}
		for _, ref := range targets {
			add("targetRefs", fieldAt(ref, "group").Text, fieldAt(ref, "kind").Text, firstText(ref, "namespace", ns), fieldAt(ref, "name").Text)
		}
	}
	return refs
}

func firstText(v Value, name, fallback string) string {
	if field, ok := valueStringField(v, name); ok {
		return field
	}
	return fallback
}

func (resources projectResourceSet) grants(from, to resourceKey) bool {
	for key, grant := range resources {
		if key.group != gatewayGroup || key.kind != "ReferenceGrant" || key.namespace != to.namespace {
			continue
		}
		spec := fieldAt(grant.artifact.Value, "spec")
		allowed := slices.ContainsFunc(fieldAt(spec, "from").List, func(ref Value) bool {
			return fieldAt(ref, "group").Text == from.group && fieldAt(ref, "kind").Text == from.kind && fieldAt(ref, "namespace").Text == from.namespace
		})
		if allowed && slices.ContainsFunc(fieldAt(spec, "to").List, func(ref Value) bool {
			return fieldAt(ref, "group").Text == to.group && fieldAt(ref, "kind").Text == to.kind && firstText(ref, "name", to.name) == to.name
		}) {
			return true
		}
	}
	return false
}

func (resources projectResourceSet) gatewayAccepts(route resourceKey, gateway projectResource, parent projectReference) bool {
	for _, listener := range fieldAt(gateway.artifact.Value, "spec", "listeners").List {
		if parent.section != "" && parent.section != fieldAt(listener, "name").Text || parent.port != "" && parent.port != fieldAt(listener, "port").Text {
			continue
		}
		rules := fieldAt(listener, "allowedRoutes")
		kinds := fieldAt(rules, "kinds").List
		if len(kinds) > 0 && !slices.ContainsFunc(kinds, func(k Value) bool {
			return firstText(k, "group", gatewayGroup) == route.group && fieldAt(k, "kind").Text == route.kind
		}) {
			continue
		}
		ns := fieldAt(rules, "namespaces")
		switch fieldAt(ns, "from").Text {
		case "All":
			return true
		case "Selector":
			raw, err := diffValueAsJSON(fieldAt(ns, "selector"))
			if err != nil {
				continue
			}
			data, err := json.Marshal(raw)
			if err != nil {
				continue
			}
			var selector metav1.LabelSelector
			if json.Unmarshal(data, &selector) != nil {
				continue
			}
			s, err := metav1.LabelSelectorAsSelector(&selector)
			if err != nil {
				continue
			}
			source := resources[resourceKey{kind: namespaceKind, name: route.namespace}]
			values := map[string]string{"kubernetes.io/metadata.name": route.namespace}
			for _, item := range fieldAt(source.artifact.Value, "metadata", "labels").Map {
				values[item.Key] = item.Value.Text
			}
			if s.Matches(labels.Set(values)) {
				return true
			}
		}
	}
	return false
}
