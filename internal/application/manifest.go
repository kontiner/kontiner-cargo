package application

import (
	"bytes"
	"fmt"
	"strconv"

	"go.yaml.in/yaml/v3"
)

type document struct {
	APIVersion string   `yaml:"apiVersion"`
	Kind       string   `yaml:"kind"`
	Metadata   metadata `yaml:"metadata"`
	Spec       any      `yaml:"spec"`
}

type metadata struct {
	Name string `yaml:"name"`
}

type member struct {
	Kind string `yaml:"kind"`
	Name string `yaml:"name"`
}

type quantities struct {
	CPU     string `yaml:"cpu"`
	Memory  string `yaml:"memory"`
	Storage string `yaml:"storage,omitempty"`
	PIDs    int    `yaml:"pids,omitempty"`
}

type variable struct {
	Name  string `yaml:"name"`
	Value string `yaml:"value"`
}

type secretRef struct {
	Ref string `yaml:"ref"`
}

type probe struct {
	Path string `yaml:"path"`
	Port int    `yaml:"port"`
}

type workload struct {
	Image     string `yaml:"image"`
	Replicas  int    `yaml:"replicas"`
	Resources struct {
		Requests quantities `yaml:"requests"`
		Limits   quantities `yaml:"limits"`
	} `yaml:"resources"`
	Env           []variable  `yaml:"env"`
	SecretEnvFrom []secretRef `yaml:"secretEnvFrom,omitempty"`
	Readiness     probe       `yaml:"readiness"`
}

type service struct {
	Workload   string `yaml:"workload"`
	Protocol   string `yaml:"protocol"`
	Port       int    `yaml:"port"`
	TargetPort int    `yaml:"targetPort"`
}

// web is the name of the Workload and the Service in each Box.
const web = "web"

// manifest describes the Box of an application. The memory is reserved, and a
// quarter of the CPU: more can be used while others do not need it.
//
// Variables are in the manifest and not in a Config, because a Config has only
// its newest contents: a rollout that fails would not go back to the old ones.
func manifest(a Application, image string, vars []Variable) (string, error) {
	w := workload{Image: image, Replicas: a.Replicas, Readiness: probe{a.HealthPath, a.Port},
		Env: []variable{{"PORT", strconv.Itoa(a.Port)}}}
	for _, v := range vars {
		if v.Secret {
			w.SecretEnvFrom = append(w.SecretEnvFrom, secretRef{v.ref})
		} else {
			w.Env = append(w.Env, variable{v.Name, *v.Value})
		}
	}
	memory := fmt.Sprintf("%dMi", a.MemoryMiB)
	w.Resources.Requests = quantities{CPU: fmt.Sprintf("%dm", max(a.CPUMillis/4, 10)), Memory: memory}
	w.Resources.Limits = quantities{CPU: fmt.Sprintf("%dm", a.CPUMillis), Memory: memory,
		Storage: fmt.Sprintf("%dMi", a.StorageMiB), PIDs: 512}

	const version = "kontiner.io/v1alpha1"
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	for _, d := range []document{
		{version, "Box", metadata{a.box}, map[string][]member{"members": {{"Workload", web}, {"Service", web}}}},
		{version, "Workload", metadata{web}, w},
		{version, "Service", metadata{web}, service{Workload: web, Protocol: "http", Port: 80, TargetPort: a.Port}},
	} {
		if err := e.Encode(d); err != nil {
			return "", err
		}
	}
	return b.String(), e.Close()
}
