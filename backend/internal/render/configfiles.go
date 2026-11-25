package render

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ConfigFile is a text file mounted read-only into every instance, for apps configured
// through files rather than variables. An app's files live in one ConfigMap, and each is
// mounted at its own path, so the rest of its folder stays as the image has it.
type ConfigFile struct {
	// Path is where the file appears in the container, such as /etc/nginx/nginx.conf.
	Path    string `json:"path"`
	Content string `json:"content"`
}

// Limits on an app's config files. A ConfigMap holds at most 1 MiB, and each file travels
// in every revision, so they are kept well under it.
const (
	MaxConfigFiles     = 20
	MaxConfigFileBytes = 256 << 10 // All of an app's files together
)

// configFilesVolume is the pod volume the files are mounted from.
const configFilesVolume = "config-files"

// configFilesName is the ConfigMap holding a workload's files. A dot can't appear in an
// app name, so it never meets another app's ConfigMap.
func configFilesName(workload string) string { return workload + ".files" }

var configKeyUnsafe = regexp.MustCompile(`[^-._a-zA-Z0-9]+`)

// key is the file's ConfigMap key: its position, then its name, which keys allow.
func (f ConfigFile) key(i int) string {
	name := configKeyUnsafe.ReplaceAllString(path.Base(f.Path), "_")
	if len(name) > 200 {
		name = name[:200]
	}
	return fmt.Sprintf("%d-%s", i, name)
}

// Digest is a short fingerprint of the file's content.
func (f ConfigFile) Digest() string {
	sum := sha256.Sum256([]byte(f.Content))
	return hex.EncodeToString(sum[:])[:7]
}

func normalizeConfigFiles(files []ConfigFile) []ConfigFile {
	if len(files) == 0 {
		return nil
	}
	out := make([]ConfigFile, len(files))
	for i, f := range files {
		p := strings.TrimSpace(f.Path)
		if p != "" {
			p = path.Clean(p)
		}
		out[i] = ConfigFile{Path: p, Content: strings.ReplaceAll(f.Content, "\r\n", "\n")}
	}
	return out
}

// reservedConfigDirs are kernel filesystems a file can't be placed in.
var reservedConfigDirs = []string{"/proc", "/sys", "/dev"}

func validateConfigFiles(s *AppSpec) error {
	files := s.ConfigFiles
	if len(files) > MaxConfigFiles {
		return fmt.Errorf("an app can have at most %d config files", MaxConfigFiles)
	}
	size := 0
	for i, f := range files {
		p := f.Path
		if p == "" || !strings.HasPrefix(p, "/") || len(p) > 256 || strings.ContainsAny(p, ":\x00\n\\") {
			return errors.New("enter the config file's full path, such as /etc/app/config.yaml")
		}
		if p == "/" || path.Base(p) == "." || path.Base(p) == ".." {
			return fmt.Errorf("%s isn't a file path. Include the file's name, such as /etc/app/config.yaml", p)
		}
		for _, r := range reservedConfigDirs {
			if p == r || strings.HasPrefix(p, r+"/") {
				return fmt.Errorf("a config file can't be placed under %s", r)
			}
		}
		if v := s.Volume; v != nil && (p == v.MountPath || strings.HasPrefix(p, v.MountPath+"/")) {
			return fmt.Errorf("%s is inside the volume at %s. Choose a path outside it", p, v.MountPath)
		}
		for _, other := range files[:i] {
			switch {
			case other.Path == p:
				return fmt.Errorf("two config files are at %s", p)
			case strings.HasPrefix(p, other.Path+"/"), strings.HasPrefix(other.Path, p+"/"):
				return fmt.Errorf("%s and %s can't both be config files: one would be a folder", other.Path, p)
			}
		}
		if !utf8.ValidString(f.Content) {
			return fmt.Errorf("%s must be text", p)
		}
		size += len(f.Content)
	}
	if size > MaxConfigFileBytes {
		return fmt.Errorf("an app's config files can hold at most %d KiB together", MaxConfigFileBytes>>10)
	}
	return nil
}

// ConfigFileList is how the change list shows config files: each path with a fingerprint
// of its content, so an edit shows as a change.
func ConfigFileList(files []ConfigFile) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path + " #" + f.Digest()
	}
	return out
}

// addConfigFiles renders a workload's ConfigMap of files and mounts each file, read-only,
// at its path with subPath, so the rest of its folder stays as the image has it. subPath
// mounts don't follow ConfigMap updates, so the content is in the pod's config hash and an
// edit rolls the workload.
func (b *builder) addConfigFiles(e Environment, workload string, labels map[string]string, pod obj, files []ConfigFile) {
	if len(files) == 0 {
		return
	}
	name := configFilesName(workload)
	data := map[string]string{}
	container := pod["containers"].([]obj)[0]
	mounts, _ := container["volumeMounts"].([]obj)
	for i, f := range files {
		k := f.key(i)
		data[k] = f.Content
		mounts = append(mounts, obj{"name": configFilesVolume, "mountPath": f.Path, "subPath": k, "readOnly": true})
	}
	container["volumeMounts"] = mounts
	b.add(obj{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta(name, e.Namespace, labels), "data": data})
	volumes, _ := pod["volumes"].([]obj)
	pod["volumes"] = append(volumes, obj{"name": configFilesVolume, "configMap": obj{"name": name, "defaultMode": 0o444}})
}
