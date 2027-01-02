package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/luchavez-technologies/larakube-go-cli/internal/image"
)

// Target is the server an environment belongs to: its name in the kubeconfig, and how SSH reaches it.
type Target struct {
	Context string
	SSH     image.Server
}

// Target reads it from .larakube.local.json, which stays on this computer.
func (p Project) Target(environment string) (Target, error) {
	var local struct {
		Environments map[string]struct {
			Cloud struct {
				Address string `json:"ip"`
				User    string `json:"user"`
				Port    int    `json:"port"`
				Key     string `json:"key"`
				Context string `json:"context"`
			} `json:"cloud"`
		} `json:"environments"`
	}
	raw, err := os.ReadFile(filepath.Join(p.Folder, ".larakube.local.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Target{}, err
	}
	if err == nil {
		if err := json.Unmarshal(raw, &local); err != nil {
			return Target{}, fmt.Errorf("read .larakube.local.json: %w", err)
		}
	}
	server := local.Environments[environment].Cloud
	if server.Address == "" || server.Key == "" {
		return Target{}, fmt.Errorf("%s has no server to reach over SSH yet: choose one with `larakube cloud:configure %s --only=target`", environment, environment)
	}

	target := Target{Context: server.Context, SSH: image.Server{User: server.User, Address: server.Address, Port: server.Port, Key: server.Key}}
	if target.Context == "" {
		target.Context = "larakube-" + server.Address
	}
	if target.SSH.User == "" {
		target.SSH.User = "larakube"
	}
	if target.SSH.Port == 0 {
		target.SSH.Port = 22
	}
	if inHome, ok := strings.CutPrefix(server.Key, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return Target{}, err
		}
		target.SSH.Key = filepath.Join(home, inHome)
	}

	return target, nil
}
