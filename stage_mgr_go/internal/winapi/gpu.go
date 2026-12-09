//go:build windows

package winapi

import (
	"strings"
	"syscall"
	"unsafe"
)

var procEnumDisplayDevicesW = user32.NewProc("EnumDisplayDevicesW")

type displayDeviceW struct {
	cb           uint32
	deviceName   [32]uint16
	deviceString [128]uint16
	stateFlags   uint32
	deviceID     [128]uint16
	deviceKey    [128]uint16
}

const (
	displayDeviceActive          = 0x00000001
	displayDevicePrimaryDevice   = 0x00000004
	displayDeviceMirroringDriver = 0x00000008
)

// PrimaryGPU returns the friendly name of the primary active display adapter
// (for example, "NVIDIA GeForce GTX 1050 Ti"), or "" if none is found.
func PrimaryGPU() string {
	var primary, hardware, fallback string
	for i := uint32(0); i < 64; i++ {
		dd := displayDeviceW{cb: uint32(unsafe.Sizeof(displayDeviceW{}))}
		r, _, _ := procEnumDisplayDevicesW.Call(0, uintptr(i), uintptr(unsafe.Pointer(&dd)), 0)
		if r == 0 {
			break
		}
		if dd.stateFlags&displayDeviceMirroringDriver != 0 {
			continue
		}
		name := strings.TrimSpace(syscall.UTF16ToString(dd.deviceString[:]))
		if name == "" {
			continue
		}
		active := dd.stateFlags&displayDeviceActive != 0
		if dd.stateFlags&displayDevicePrimaryDevice != 0 && active {
			primary = name
			break
		}
		if active && hardware == "" && !IsSoftwareGPUName(name) {
			hardware = name
		}
		if active && fallback == "" {
			fallback = name
		}
	}
	switch {
	case primary != "":
		return primary
	case hardware != "":
		return hardware
	default:
		return fallback
	}
}

// IsSoftwareGPUName reports whether an adapter description looks like a
// software fallback renderer rather than a hardware GPU.
func IsSoftwareGPUName(name string) bool {
	s := strings.ToLower(strings.TrimSpace(name))
	if s == "" {
		return true
	}
	return strings.Contains(s, "microsoft basic") ||
		strings.Contains(s, "warp") ||
		strings.Contains(s, "remote display")
}
