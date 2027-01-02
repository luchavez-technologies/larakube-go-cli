// Package project puts a person's own project on a server, from the files the LaraKube CLI wrote for it.
package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/kyaml/filesys"
)

// Project is what .larakube.json says about one.
type Project struct {
	Name      string `json:"name"`
	Framework string `json:"framework"`
	Folder    string `json:"-"`
}

// Read finds the project in a folder.
func Read(folder string) (Project, error) {
	found := Project{Folder: folder}
	raw, err := os.ReadFile(filepath.Join(folder, ".larakube.json")) //nolint:gosec // The folder is the one the person is in.
	if errors.Is(err, os.ErrNotExist) {
		return found, fmt.Errorf("%s has no .larakube.json: open the folder of a LaraKube project", folder)
	}
	if err != nil {
		return found, err
	}
	if err := json.Unmarshal(raw, &found); err != nil {
		return found, fmt.Errorf("read .larakube.json: %w", err)
	}
	if found.Name == "" {
		return found, errors.New(".larakube.json has no name for the project")
	}
	// The image of these builds everything itself. The others need packages that are put in the folder first.
	if !slices.Contains([]string{"laravel-go", "laravel-rust"}, found.Framework) {
		return found, fmt.Errorf("only Laravel Go and Laravel Rust projects can be deployed this way: use `larakube cloud:deploy` for %s", found.Name)
	}

	return found, nil
}

// Dockerfile is the one the LaraKube CLI wrote.
func (p Project) Dockerfile() string { return filepath.Join(p.Folder, "Dockerfile."+p.Framework) }

// kinds are what a project may bring. Each belongs to the project's own place on the server. Anything that gives
// rights or reaches other projects is left out.
func kinds() []string {
	return []string{
		"Deployment", "StatefulSet", "CronJob", "Job", "HorizontalPodAutoscaler", "Service", "Ingress", "Middleware",
		"ConfigMap", "Secret", "PersistentVolumeClaim", "ServiceAccount",
	}
}

// Files are a project's objects for one environment, and the namespace they all go to.
type Files struct {
	Namespace string
	Objects   []map[string]any
}

// Files reads them from the project's folder, as "kubectl kustomize" does.
func (p Project) Files(environment string) (Files, error) {
	if environment == "" || environment == "local" || environment != filepath.Base(environment) {
		return Files{}, fmt.Errorf("%q is not an environment on a server", environment)
	}
	folder := filepath.Join(p.Folder, ".infrastructure", "k8s", "overlays", environment)
	if _, err := os.Stat(folder); err != nil {
		return Files{}, fmt.Errorf("%s has no environment %s: make it with `larakube env %s`", p.Name, environment, environment)
	}
	built, err := krusty.MakeKustomizer(krusty.MakeDefaultOptions()).Run(filesys.MakeFsOnDisk(), folder)
	if err != nil {
		return Files{}, fmt.Errorf("read the files of %s: %w", environment, err)
	}

	var files Files
	for _, one := range built.Resources() {
		object, err := one.Map()
		if err != nil {
			return Files{}, fmt.Errorf("read %s %s: %w", one.GetKind(), one.GetName(), err)
		}
		if one.GetKind() == "Namespace" {
			continue
		}
		namespace := one.GetNamespace()
		switch {
		case !slices.Contains(kinds(), one.GetKind()):
			return Files{}, fmt.Errorf("%s %s can't be part of a project", one.GetKind(), one.GetName())
		case namespace == "" || (files.Namespace != "" && namespace != files.Namespace):
			return Files{}, fmt.Errorf("%s %s is not in the project's own namespace", one.GetKind(), one.GetName())
		}
		files.Namespace = namespace
		files.Objects = append(files.Objects, object)
	}
	if len(files.Objects) == 0 {
		return Files{}, fmt.Errorf("the files of %s are empty", environment)
	}

	return files, nil
}

// use makes every copy of the project run an image. Images of others, such as a database, stay.
func (f Files) use(name, image string) error {
	found := false
	walk(f.Objects, func(object map[string]any) {
		if current, ok := object["image"].(string); ok && withoutTag(current) == name {
			object["image"], found = image, true
		}
	})
	if !found {
		return fmt.Errorf("nothing in the files runs the image %s", name)
	}

	return nil
}

func withoutTag(image string) string {
	image, _, _ = strings.Cut(image, "@")
	if colon := strings.LastIndex(image, ":"); colon > strings.LastIndex(image, "/") {
		return image[:colon]
	}

	return image
}

// walk visits every object inside another.
func walk(value any, visit func(map[string]any)) {
	switch value := value.(type) {
	case map[string]any:
		visit(value)
		for _, inner := range value {
			walk(inner, visit)
		}
	case []map[string]any:
		for _, inner := range value {
			walk(inner, visit)
		}
	case []any:
		for _, inner := range value {
			walk(inner, visit)
		}
	}
}
