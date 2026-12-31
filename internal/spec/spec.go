package spec

import (
	"embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

//go:embed specs
var specsFS embed.FS

// MicrovmSpec contains the host-side executables and guest connection
// settings needed by the microvm launcher. It is present only for boxes that
// explicitly select the microvm backend.
type MicrovmSpec struct {
	Runner           string `json:"runner"`
	Shutdown         string `json:"shutdown"`
	Virtiofsd        string `json:"virtiofsd"`
	VirtiofsdSandbox string `json:"virtiofsdSandbox,omitempty"`
	SSH              string `json:"ssh"`
	SSHKeygen        string `json:"sshKeygen"`
	User             string `json:"user"`
	Workspace        string `json:"workspace,omitempty"`
}

type Spec struct {
	Backend        string       `json:"backend,omitempty"`
	Microvm        *MicrovmSpec `json:"microvm,omitempty"`
	AppName        string       `json:"appName"`
	Image          string       `json:"image"`
	ImageStream    string       `json:"imageStream"`
	Sleep          string       `json:"sleep"`
	Init           string       `json:"init"`
	SandboxPath    string       `json:"sandboxPath"`
	NixpkgsPath    string       `json:"nixpkgsPath"`
	MountsRO       []string     `json:"mountsRO"`
	MountsRW       []string     `json:"mountsRW"`
	MountsTry      []string     `json:"mountsTry"`
	MountsTryRO    []string     `json:"mountsTryRO"`
	EnvPass        []string     `json:"envPass"`
	EnvPrefixes    []string     `json:"envPrefixes"`
	EnvFile        string       `json:"envFile"`
	ContainerFlags []string     `json:"containerFlags"`
	PromptSuffix   string       `json:"promptSuffix"`
	Shell          string       `json:"shell,omitempty"`
}

// BackendName returns the selected backend, defaulting to Podman for specs
// written before backend selection existed.
func (s Spec) BackendName() string {
	if s.Backend == "" {
		return "podman"
	}
	return s.Backend
}

// Load reads the embedded spec of one box. The box name selects the file
// specs/<box>.json inside the embedded FS.
func Load(box string) (Spec, error) {
	data, err := JSON(box)
	if err != nil {
		return Spec{}, err
	}
	var s Spec
	err = json.Unmarshal(data, &s)
	return s, err
}

// JSON returns the raw embedded spec document of one box.
func JSON(box string) ([]byte, error) {
	data, err := specsFS.ReadFile("specs/" + box + ".json")
	if err != nil {
		return nil, fmt.Errorf("unknown box %q", box)
	}
	return data, nil
}

// Boxes lists the embedded box names, sorted.
func Boxes() []string {
	entries, err := specsFS.ReadDir("specs")
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		names = append(names, strings.TrimSuffix(e.Name(), ".json"))
	}
	sort.Strings(names)
	return names
}
