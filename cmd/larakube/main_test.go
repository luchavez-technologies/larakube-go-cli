package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/rogpeppe/go-internal/testscript"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Runs the program itself, as a person or a script would. Each file in testdata/script is one story:
// commands and what they must print, then the answers of a made-up server, one file per API path.
func TestMain(m *testing.M) {
	testscript.Main(m, map[string]func(){"larakube": main})
}

func TestScripts(t *testing.T) {
	t.Parallel()

	testscript.Run(t, testscript.Params{
		Dir:                 "testdata/script",
		RequireExplicitExec: true,
		RequireUniqueNames:  true,
		Setup: func(env *testscript.Env) error {
			folder := filepath.Join(env.WorkDir, "server")
			server := httptest.NewServer(withExec(filepath.Join(env.WorkDir, "container"), fakeServer(folder)))
			env.Defer(server.Close)

			kubeconfig := filepath.Join(env.WorkDir, "kubeconfig")
			env.Setenv("KUBECONFIG", kubeconfig)

			return os.WriteFile(kubeconfig, fmt.Appendf(nil, `apiVersion: v1
kind: Config
current-context: example
contexts: [{name: example, context: {cluster: example, user: example}}]
clusters: [{name: example, cluster: {server: %q}}]
users: [{name: example, user: {}}]
`, server.URL), 0o600)
		},
	})
}

// fakeServer answers a GET for /api/v1/pods with the file api/v1/pods.json. A path without a file does not
// exist, and one with a .status file is refused with that code. A PATCH is taken and changes nothing: what a
// command sends is tested where it is made.
func fakeServer(dir string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := filepath.ToSlash(filepath.Clean(r.URL.Path))[1:]

		var refused int
		if raw, err := os.ReadFile(filepath.Join(dir, path+".status")); err == nil {
			_, _ = fmt.Sscan(string(raw), &refused)
			writeFailure(w, refused)

			return
		}

		// Logs are plain text, one file per container: pods/web-1/log-app.txt.
		if raw, err := os.ReadFile(filepath.Join(dir, path+"-"+filepath.Base(r.URL.Query().Get("container"))+".txt")); err == nil {
			_, _ = w.Write(raw)

			return
		}

		raw, err := os.ReadFile(filepath.Join(dir, path+".json"))
		if err != nil || r.Method != http.MethodGet && r.Method != http.MethodPatch {
			writeFailure(w, http.StatusNotFound)

			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(encodeSecret(raw))
	})
}

// withExec runs what a command starts in a container in a shell on this computer, and answers as a server does:
// what it printed, then how it ended.
func withExec(container string, next http.Handler) http.Handler {
	upgrader := websocket.Upgrader{Subprotocols: []string{"v5.channel.k8s.io"}}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/exec") {
			next.ServeHTTP(w, r)

			return
		}

		const stdout, status = 1, 3
		command := r.URL.Query()["command"]
		process := exec.CommandContext(r.Context(), command[0], command[1:]...)
		process.Env = append(os.Environ(), "TMPDIR="+container)
		process.Dir = container
		printed, err := process.Output()

		ended := metav1.Status{Status: metav1.StatusSuccess}
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			ended = metav1.Status{Status: metav1.StatusFailure, Reason: "NonZeroExitCode", Details: &metav1.StatusDetails{
				Causes: []metav1.StatusCause{{Type: "ExitCode", Message: strconv.Itoa(failed.ExitCode())}},
			}}
		}
		answer, _ := json.Marshal(ended)

		connection, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = connection.Close() }()
		_ = connection.WriteMessage(websocket.BinaryMessage, append([]byte{stdout}, printed...))
		_ = connection.WriteMessage(websocket.BinaryMessage, append([]byte{status}, answer...))
		_ = connection.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
	})
}

func writeFailure(w http.ResponseWriter, code int) {
	reason := map[int]string{http.StatusForbidden: "Forbidden", http.StatusUnauthorized: "Unauthorized"}[code]
	if reason == "" {
		reason = "NotFound"
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": reason, "code": code,
	})
}

// encodeSecret lets a story write a Secret in plain text, under stringData, as a real server would accept it.
func encodeSecret(raw []byte) []byte {
	var object map[string]any
	if json.Unmarshal(raw, &object) != nil || object["stringData"] == nil {
		return raw
	}

	data := map[string][]byte{}
	for key, value := range object["stringData"].(map[string]any) {
		data[key] = fmt.Append(nil, value)
	}
	delete(object, "stringData")
	object["data"] = data
	encoded, _ := json.Marshal(object)

	return encoded
}
