// SPDX-License-Identifier: GPL-3.0-only

// Package storage generates tailored host-admin commands for Off-Jail (FreeBSD UFS/ZFS)
// and Off-Chroot (init-neutral Linux) storage locations, shared by both the Web UI
// and the shostakovich CLI.
package storage

import (
	"fmt"
	"strings"
)

type HostOS string

const (
	HostFreeBSDUFS HostOS = "freebsd_ufs"
	HostFreeBSDZFS HostOS = "freebsd_zfs"
	HostLinux      HostOS = "linux_fs"
)

type AccessMode string

const (
	AccessManaged          AccessMode = "managed"
	AccessExistingReadOnly AccessMode = "existing_readonly"
	AccessExistingSharedRW AccessMode = "existing_shared_rw"
)

type JailConfigLayout string

const (
	JailConfD       JailConfigLayout = "jail_conf_d" // /etc/jail.conf.d/<name>.conf
	JailLegacyNamed JailConfigLayout = "jail_named"  // /etc/jail.<name>.conf
	JailCentral     JailConfigLayout = "jail_conf"   // /etc/jail.conf
	JailFstab       JailConfigLayout = "mount_fstab" // mount.fstab file
)

// OffJailRequest captures the operator's actual names and paths (never hardcoded).
type OffJailRequest struct {
	OS              HostOS
	Access          AccessMode
	ContainerName   string // e.g. "streaming-server"
	ContainerRoot   string // e.g. "/usr/local/jails/streaming-server" or "/srv/shostakovich"
	HostPath        string // e.g. "/tank/streaming-server/media"
	ZFSDataset      string // e.g. "tank/streaming-server/media" (FreeBSD ZFS only)
	InsideMountPath string // e.g. "/var/db/shostakovich/locations/media"
	AppUID          int    // e.g. 747 (shostakovich FreeBSD port UID)
	AppGID          int    // e.g. 747 (shostakovich FreeBSD port GID)
	SharedGroupName string // e.g. "music" (for AccessExistingSharedRW)
	SharedGID       int    // e.g. 1001
	JailLayout      JailConfigLayout
}

// RenderHostSetupCommands returns the exact commands the host administrator runs
// with administrative privileges before Shostakovich verifies access.
func RenderHostSetupCommands(req OffJailRequest) string {
	var b strings.Builder
	fullMountTarget := strings.TrimRight(req.ContainerRoot, "/") + "/" + strings.TrimLeft(req.InsideMountPath, "/")
	mountMode := "rw"
	if req.Access == AccessExistingReadOnly {
		mountMode = "ro"
	}

	switch req.OS {
	case HostFreeBSDZFS, HostFreeBSDUFS:
		if req.OS == HostFreeBSDZFS && req.Access == AccessManaged && req.ZFSDataset != "" {
			fmt.Fprintf(&b, "zfs create -o setuid=off -o exec=off -o atime=off -o recordsize=1M %s\n", req.ZFSDataset)
		} else if req.OS == HostFreeBSDZFS && req.ZFSDataset != "" && req.Access == AccessExistingSharedRW {
			fmt.Fprintf(&b, "zfs set setuid=off exec=off aclmode=passthrough aclinherit=passthrough %s\n", req.ZFSDataset)
		} else if req.Access == AccessManaged {
			fmt.Fprintf(&b, "mkdir -p %s\n", req.HostPath)
		}

		switch req.Access {
		case AccessManaged:
			fmt.Fprintf(&b, "chown -R %d:%d %s\n", req.AppUID, req.AppGID, req.HostPath)
			fmt.Fprintf(&b, "find %s -type d -exec chmod 0750 {} +\n", req.HostPath)
			fmt.Fprintf(&b, "find %s -type f -exec chmod 0640 {} +\n", req.HostPath)
		case AccessExistingSharedRW:
			fmt.Fprintf(&b, "pw groupadd %s -g %d\n", req.SharedGroupName, req.SharedGID)
			fmt.Fprintf(&b, "chgrp -R %d %s\n", req.SharedGID, req.HostPath)
			fmt.Fprintf(&b, "find %s -type d -exec chmod 2775 {} +\n", req.HostPath)
			fmt.Fprintf(&b, "find %s -type f -exec chmod 0664 {} +\n", req.HostPath)
			fmt.Fprintf(&b, "jexec %s pw groupadd %s -g %d -M shostakovich\n", req.ContainerName, req.SharedGroupName, req.SharedGID)
		}

		fmt.Fprintf(&b, "mkdir -p %s\n", fullMountTarget)
		fmt.Fprintf(&b, "mount -t nullfs -o %s,nosuid,noexec %s %s\n", mountMode, req.HostPath, fullMountTarget)

		switch req.JailLayout {
		case JailFstab:
			fmt.Fprintf(&b, "# Persist in jail mount.fstab:\n%s %s nullfs %s,nosuid,noexec 0 0\n", req.HostPath, fullMountTarget, mountMode)
		default:
			confFile := "/etc/jail.conf"
			if req.JailLayout == JailConfD {
				confFile = fmt.Sprintf("/etc/jail.conf.d/%s.conf", req.ContainerName)
			} else if req.JailLayout == JailLegacyNamed {
				confFile = fmt.Sprintf("/etc/jail.%s.conf", req.ContainerName)
			}
			fmt.Fprintf(&b, "# Persist inside %s (%s block):\nmount += \"%s %s nullfs %s,nosuid,noexec 0 0\";\n",
				confFile, req.ContainerName, req.HostPath, fullMountTarget, mountMode)
		}

		if req.Access == AccessExistingSharedRW {
			fmt.Fprintf(&b, "jexec %s service shostakovich restart\n", req.ContainerName)
		}

	case HostLinux:
		if req.Access == AccessManaged {
			fmt.Fprintf(&b, "mkdir -p %s\n", req.HostPath)
			fmt.Fprintf(&b, "chown -R %d:%d %s\n", req.AppUID, req.AppGID, req.HostPath)
			fmt.Fprintf(&b, "find %s -type d -exec chmod 0750 {} +\n", req.HostPath)
			fmt.Fprintf(&b, "find %s -type f -exec chmod 0640 {} +\n", req.HostPath)
		} else if req.Access == AccessExistingSharedRW {
			fmt.Fprintf(&b, "groupadd -g %d %s\n", req.SharedGID, req.SharedGroupName)
			fmt.Fprintf(&b, "chgrp -R %d %s\n", req.SharedGID, req.HostPath)
			fmt.Fprintf(&b, "find %s -type d -exec chmod 2775 {} +\n", req.HostPath)
			fmt.Fprintf(&b, "find %s -type f -exec chmod 0664 {} +\n", req.HostPath)
			fmt.Fprintf(&b, "usermod -aG %s shostakovich\n", req.SharedGroupName)
		}
		fmt.Fprintf(&b, "mkdir -p %s\n", fullMountTarget)
		fmt.Fprintf(&b, "# Add to /etc/fstab (init-neutral across s6, dinit, OpenRC, and systemd):\n")
		fmt.Fprintf(&b, "%s %s none bind,%s,nosuid,nodev,noexec 0 0\n", req.HostPath, fullMountTarget, mountMode)
		fmt.Fprintf(&b, "mount %s\n", fullMountTarget)
	}

	return b.String()
}
