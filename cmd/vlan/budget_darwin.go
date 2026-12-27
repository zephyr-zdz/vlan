package main

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

// Darwin ACLs can grant access independently of mode bits. Ask getattrlist
// for just ATTR_CMN_EXTENDED_SECURITY, without following the last component.
func budgetACL(path string) bool {
	name, err := unix.BytePtrFromString(path)
	if err != nil {
		return false
	}
	attrs := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_EXTENDED_SECURITY}
	var buf [512]uint32
	_, _, errno := unix.Syscall6(unix.SYS_GETATTRLIST, uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&buf)), unsafe.Sizeof(buf), unix.FSOPT_NOFOLLOW, 0)
	return errno == 0 && denyOnly(buf[:])
}

// The length word precedes an attrreference_t (relative byte offset and
// size). A kauth_filesec has 11 words before its array of 6-word entries.
// Accept only complete records and KAUTH_ACE_DENY, e.g. deny delete on home.
func denyOnly(b []uint32) bool {
	if len(b) < 3 || b[1] != 8 || b[0] < 12 || int(b[0]) > len(b)*4 || b[2] != b[0]-12 {
		return false
	}
	if b[2] == 0 {
		return true
	}
	const fileSecMagic = 0x012cc16d // KAUTH_FILESEC_MAGIC
	if b[2] < 44 || b[3] != fileSecMagic || (b[2]-44)%24 != 0 || b[12] != (b[2]-44)/24 {
		return false
	}
	for i := 0; i < int(b[12]); i++ {
		if b[18+6*i]&0xf != 2 {
			return false
		}
	}
	return true
}
