package application

import (
	"bytes"
	"fmt"
	"slices"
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
	User          string      `yaml:"user,omitempty"`
	Replicas      int         `yaml:"replicas"`
	Resources     resources   `yaml:"resources"`
	Env           []variable  `yaml:"env"`
	SecretEnvFrom []secretRef `yaml:"secretEnvFrom,omitempty"`
	Readiness     probe       `yaml:"readiness"`
	// Kontiner asks for these before each pull.
	ImagePullSecrets []secretRef `yaml:"imagePullSecrets,omitempty"`
	Volumes          []mount     `yaml:"volumes,omitempty"`
}

type service struct {
	Workload   string   `yaml:"workload"`
	Protocol   string   `yaml:"protocol"`
	Port       int      `yaml:"port"`
	TargetPort int      `yaml:"targetPort"`
	ShareWith  []string `yaml:"shareWith,omitempty"`
}

type boxSpec struct {
	NetworkGroup string        `yaml:"networkGroup"`
	Members      []sizedMember `yaml:"members"`
}

type ingress struct {
	Host    string `yaml:"host"`
	Path    string `yaml:"path"`
	Service string `yaml:"service"`
	TLSRef  string `yaml:"tlsRef"`
}

// wildcard is the certificate that the operator gave to Kontiner. Only its
// entrance has the key.
const wildcard = "platform-wildcard"

// ownCertificate is the Secret with the certificate of a custom domain. Nobody
// makes it, so Kontiner fills it with a self-signed one, and renews that. It is
// enough behind a proxy of the customer, such as Cloudflare, that shows visitors
// its own.
const ownCertificate = "custom-domain"

// PullSecret is the Secret in the Box of an application that has the account to
// pull its images. Its values are replaced now and then.
const PullSecret = "image-pull"

// web is the name of the Workload, the Service, and the Ingress in each Box.
const web = "web"

// manifest describes the Box of an application.
//
// Variables are in the manifest and not in a Config, because a Config has only
// its newest contents: a rollout that fails would not go back to the old ones.
func manifest(e Environment, a Application, image string, vars []Variable) (string, error) {
	w := workload{Image: image, Replicas: a.Replicas, Readiness: probe{a.HealthPath, a.Port},
		Env: []variable{{"PORT", strconv.Itoa(a.Port)}}}
	if a.Stopped {
		w.Replicas = 0
	}
	for _, v := range vars {
		if v.Secret {
			// The variables of a database share one.
			if slices.Contains(w.SecretEnvFrom, secretRef{v.ref}) {
				continue
			}
			w.SecretEnvFrom = append(w.SecretEnvFrom, secretRef{v.ref})
		} else {
			w.Env = append(w.Env, variable{v.Name, *v.Value})
		}
	}
	if a.privateImage {
		w.ImagePullSecrets = []secretRef{{PullSecret}}
	}
	w.Resources = limits(a.CPUMillis, a.MemoryMiB, a.StorageMiB)
	members := []sizedMember{{member{"Workload", web}, ""}, {member{"Service", web}, ""}}
	path := a.VolumePath
	if a.Template != "" {
		t, ok := findApplicationTemplate(a.Template)
		if !ok {
			return "", fmt.Errorf("no application template %q", a.Template)
		}
		w.User = t.user
		path = t.data
		for _, v := range t.env {
			// One of the customer goes first.
			if !slices.ContainsFunc(vars, func(x Variable) bool { return x.Name == v.Name }) {
				w.Env = append(w.Env, v)
			}
		}
	}
	if a.VolumeGiB > 0 {
		w.Volumes = []mount{{Name: a.box, MountPath: path}}
		members = append(members, sizedMember{member{"Volume", a.box}, fmt.Sprintf("%dGi", a.VolumeGiB)})
	}
	var public []document
	if host := a.host(); host != "" {
		members = append(members, sizedMember{member{"Ingress", web}, ""})
		public = []document{{version, "Ingress", metadata{web}, ingress{Host: host, Path: "/", Service: web, TLSRef: wildcard}}}
	}
	if a.Public && a.CustomDomain != "" {
		members = append(members, sizedMember{member{"Ingress", ownCertificate}, ""})
		public = append(public, document{version, "Ingress", metadata{ownCertificate}, ingress{Host: a.CustomDomain, Path: "/", Service: web, TLSRef: ownCertificate}})
	}
	return encode(append([]document{
		{version, "Box", metadata{a.box}, boxSpec{e.networkGroup(), members}},
		{version, "Workload", metadata{web}, w},
		{version, "Service", metadata{web}, service{Workload: web, Protocol: "http", Port: 80, TargetPort: a.Port}},
	}, public...)...)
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
