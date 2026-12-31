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

type resources struct {
	Requests quantities `yaml:"requests"`
	Limits   quantities `yaml:"limits"`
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
	Image         string      `yaml:"image"`
	Replicas      int         `yaml:"replicas"`
	Resources     resources   `yaml:"resources"`
	Env           []variable  `yaml:"env"`
	SecretEnvFrom []secretRef `yaml:"secretEnvFrom,omitempty"`
	Readiness     probe       `yaml:"readiness"`
	// Kontiner asks for these before each pull.
	ImagePullSecrets []secretRef `yaml:"imagePullSecrets,omitempty"`
}

type service struct {
	Workload   string   `yaml:"workload"`
	Protocol   string   `yaml:"protocol"`
	Port       int      `yaml:"port"`
	TargetPort int      `yaml:"targetPort"`
	ShareWith  []string `yaml:"shareWith,omitempty"`
}

// PullSecret is the Secret in the Box of an application that has the account to
// pull its images. Its values are replaced now and then.
const PullSecret = "image-pull"

// web is the name of the Workload and the Service in each Box.
const web = "web"

// manifest describes the Box of an application.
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
	if a.privateImage {
		w.ImagePullSecrets = []secretRef{{PullSecret}}
	}
	w.Resources = limits(a.CPUMillis, a.MemoryMiB, a.StorageMiB)
	return encode(
		document{version, "Box", metadata{a.box}, map[string][]member{"members": {{"Workload", web}, {"Service", web}}}},
		document{version, "Workload", metadata{web}, w},
		document{version, "Service", metadata{web}, service{Workload: web, Protocol: "http", Port: 80, TargetPort: a.Port}},
	)
}

// limits reserves the memory, and a quarter of the CPU: more can be used while
// others do not need it.
func limits(cpuMillis, memoryMiB, storageMiB int) resources {
	memory := fmt.Sprintf("%dMi", memoryMiB)
	return resources{
		Requests: quantities{CPU: fmt.Sprintf("%dm", max(cpuMillis/4, 10)), Memory: memory},
		Limits:   quantities{CPU: fmt.Sprintf("%dm", cpuMillis), Memory: memory, Storage: fmt.Sprintf("%dMi", storageMiB), PIDs: 512},
	}
}

const version = "kontiner.io/v1alpha1"

func encode(documents ...document) (string, error) {
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	for _, d := range documents {
		if err := e.Encode(d); err != nil {
			return "", err
		}
	}
	return b.String(), e.Close()
}
