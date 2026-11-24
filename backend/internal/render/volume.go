package render

import (
	"crypto/rand"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// Volume is persistent storage mounted into every instance. An app with a volume runs as
// a StatefulSet, so each instance gets its own claim, made from the cluster's default
// storage class.
type Volume struct {
	// Name is the claim template's name, made once when the volume is attached and never
	// shown. It stays the same when the mount path changes, so the data stays too.
	Name      string `json:"name"`
	MountPath string `json:"mountPath"`
	SizeGi    int32  `json:"sizeGi"`
}

// A volume's size is a whole number of GiB in this range.
const (
	MinVolumeSize = 1
	MaxVolumeSize = 100
)

// DefaultVolumeSize is the size a new volume gets.
const DefaultVolumeSize = 5

var volumeNamePattern = regexp.MustCompile(`^data-[a-z0-9]{6}$`)

// NewVolumeName makes a claim template name for a volume that is being attached.
func NewVolumeName() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return "data-" + string(b)
}

// Summary is how the change list shows a volume.
func (v *Volume) Summary() string {
	if v == nil {
		return "None"
	}
	return fmt.Sprintf("%s, %d Gi", v.MountPath, v.SizeGi)
}

// Quantity is the volume's size as Kubernetes writes it.
func (v Volume) Quantity() string { return strconv.Itoa(int(v.SizeGi)) + "Gi" }

func (v *Volume) normalize() {
	p := strings.TrimSpace(v.MountPath)
	if p != "" {
		p = path.Clean(p)
	}
	v.MountPath = p
	if v.SizeGi == 0 {
		v.SizeGi = DefaultVolumeSize
	}
}

// reservedMounts are paths a volume would break the container by hiding.
var reservedMounts = []string{"/proc", "/sys", "/dev", "/etc", "/bin", "/sbin", "/lib", "/usr"}

func (v *Volume) validate(s *AppSpec) error {
	if !volumeNamePattern.MatchString(v.Name) {
		return errors.New("the volume has no name; detach it and attach it again")
	}
	p := v.MountPath
	if p == "" || !strings.HasPrefix(p, "/") || len(p) > 256 || strings.ContainsAny(p, ":\x00\n") {
		return errors.New("enter the volume's mount path, such as /data")
	}
	if p == "/" {
		return errors.New("a volume can't be mounted at /. Choose a folder such as /data")
	}
	for _, r := range reservedMounts {
		if p == r || strings.HasPrefix(p, r+"/") {
			return fmt.Errorf("a volume can't be mounted under %s, which the container needs", r)
		}
	}
	if s.AppSecurity.Effective().ReadOnlyRootFilesystem && (p == "/tmp" || strings.HasPrefix(p, "/tmp/")) {
		return errors.New("/tmp already holds temporary files on a read-only filesystem. Choose another mount path")
	}
	if v.SizeGi < MinVolumeSize || v.SizeGi > MaxVolumeSize {
		return fmt.Errorf("a volume's size must be between %d and %d Gi", MinVolumeSize, MaxVolumeSize)
	}
	if !s.Deploy.IsStateful() {
		return errors.New("an app with a volume runs as stateful, so each instance keeps its own data")
	}
	return nil
}

// CheckVolumeChange says whether a volume may go from what is deployed to next. A claim
// can grow but never shrink.
func CheckVolumeChange(deployed, next *Volume) error {
	if deployed == nil || next == nil || deployed.Name != next.Name {
		return nil
	}
	if next.SizeGi < deployed.SizeGi {
		return fmt.Errorf("a volume can grow but not shrink. It's %d Gi now", deployed.SizeGi)
	}
	return nil
}
