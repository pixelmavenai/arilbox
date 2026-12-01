// Package catalog implements the app catalog (SPEC §11): manifests, the
// app-runner template, and install, update and uninstall jobs.
package catalog

import (
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
)

// App-runner template (SPEC §5.5). Bump the version suffix whenever
// AppRunnerSteps change: a new name gives a new template, and containers
// cloned from the old one keep working.
const (
	AppRunnerName    = "app-runner-debian13-v1"
	AppRunnerBuilder = containers.BuilderPrefix + AppRunnerName
)

// AppRunnerTemplate returns the app-runner template spec on pool ("" = the
// default pool).
func AppRunnerTemplate(pool string) (containers.TemplateSpec, error) {
	name, err := core.ParseContainerName(AppRunnerName)
	if err != nil {
		return containers.TemplateSpec{}, err
	}
	builder, err := core.ParseContainerName(AppRunnerBuilder)
	if err != nil {
		return containers.TemplateSpec{}, err
	}
	return containers.TemplateSpec{
		Name: name, Builder: builder, Pool: pool,
		From:  arilxc.Template{Distro: "debian", Release: "13"},
		Steps: AppRunnerSteps(),
	}, nil
}

// cdiUnit generates the NVIDIA CDI spec at every boot when the container has
// a GPU (the LXC hook mounts /dev/nvidia0), so Podman containers can use it
// with --device nvidia.com/gpu=all. /run/cdi is rebuilt each boot, so a host
// driver upgrade needs only a restart.
const cdiUnit = `[Unit]
Description=Generate the NVIDIA CDI spec for Podman (Arilbox)
ConditionPathExists=/dev/nvidia0
Before=multi-user.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/bin/nvidia-ctk cdi generate --output=/run/cdi/nvidia.yaml

[Install]
WantedBy=multi-user.target
`

// CDIUnitName is the unit app containers order themselves after.
const CDIUnitName = "arilbox-cdi.service"

const nvidiaRepo = "deb [signed-by=/usr/share/keyrings/nvidia-container-toolkit.asc] https://nvidia.github.io/libnvidia-container/stable/deb/$(ARCH) /\n"

func aptGet(args ...string) []string {
	return append([]string{"env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "-y", "-q", "-o", "Dpkg::Use-Pty=0"}, args...)
}

// AppRunnerSteps provision the app-runner template: Podman, curl and the
// NVIDIA container toolkit (for CDI), then a clean machine identity so each
// clone gets its own machine-id (and DHCP identity) and hostname.
func AppRunnerSteps() []containers.ProvisionStep {
	return []containers.ProvisionStep{
		{Label: "Updating package lists", Cmd: aptGet("update")},
		{Label: "Installing Podman", Cmd: aptGet("install", "podman", "curl", "ca-certificates"), Timeout: 20 * time.Minute},
		{Label: "Adding the NVIDIA container toolkit repository", Cmd: []string{"curl", "-fsSL", "--retry", "3",
			"-o", "/usr/share/keyrings/nvidia-container-toolkit.asc", "https://nvidia.github.io/libnvidia-container/gpgkey"}, Timeout: 2 * time.Minute},
		{Label: "Adding the NVIDIA container toolkit repository", Cmd: []string{"tee", "/etc/apt/sources.list.d/nvidia-container-toolkit.list"}, Stdin: []byte(nvidiaRepo)},
		{Label: "Updating package lists", Cmd: aptGet("update")},
		{Label: "Installing the NVIDIA container toolkit", Cmd: aptGet("install", "nvidia-container-toolkit-base")},
		{Label: "Installing the GPU (CDI) unit", Cmd: []string{"tee", "/etc/systemd/system/" + CDIUnitName}, Stdin: []byte(cdiUnit)},
		{Label: "Installing the GPU (CDI) unit", Cmd: []string{"systemctl", "enable", CDIUnitName}},
		{Label: "Cleaning up", Cmd: aptGet("clean")},
		{Label: "Cleaning up", Cmd: []string{"rm", "-rf", "/var/lib/apt/lists"}},
		{Label: "Resetting the machine identity", Cmd: []string{"truncate", "-s", "0", "/etc/machine-id"}},
		{Label: "Resetting the machine identity", Cmd: []string{"rm", "-f", "/var/lib/dbus/machine-id", "/etc/hostname"}},
	}
}
