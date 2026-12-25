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

type Spec struct {
	AppName        string   `json:"appName"`
	Image          string   `json:"image"`
	ImageStream    string   `json:"imageStream"`
	Sleep          string   `json:"sleep"`
	Init           string   `json:"init"`
	SandboxPath    string   `json:"sandboxPath"`
	NixpkgsPath    string   `json:"nixpkgsPath"`
	MountsRO       []string `json:"mountsRO"`
	MountsRW       []string `json:"mountsRW"`
	MountsTry      []string `json:"mountsTry"`
	MountsTryRO    []string `json:"mountsTryRO"`
	EnvPass        []string `json:"envPass"`
	EnvPrefixes    []string `json:"envPrefixes"`
	EnvFile        string   `json:"envFile"`
	ContainerFlags []string `json:"containerFlags"`
	PromptSuffix   string   `json:"promptSuffix"`
	Shell          string   `json:"shell,omitempty"`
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
