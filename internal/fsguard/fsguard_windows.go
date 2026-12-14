//go:build windows

package fsguard

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Access rights that let a principal change a file, a directory's entries, or the security descriptor.
const (
	fileWriteData       = 0x0002
	fileAppendData      = 0x0004
	fileWriteEA         = 0x0010
	fileDeleteChild     = 0x0040
	fileWriteAttributes = 0x0100
	accessDelete        = 0x00010000
	writeDAC            = 0x00040000
	writeOwner          = 0x00080000
	genericAll          = 0x10000000
	genericWrite        = 0x40000000

	// contentsRights covers any change to bytes, entries, attributes, deletion or permissions.
	contentsRights = fileWriteData | fileAppendData | fileWriteEA | fileDeleteChild | fileWriteAttributes | accessDelete | writeDAC | writeOwner | genericAll | genericWrite
	// ancestorRights covers replacing existing entries; adding new entries is allowed, as in a sticky directory.
	ancestorRights = fileDeleteChild | accessDelete | writeDAC | writeOwner | genericAll

	accessAllowedACEType = 0
	accessDeniedACEType  = 1
	inheritOnlyACE       = 0x08
)

// trustedSIDs are the built-in principals that already control the whole machine.
var trustedSIDs = []string{
	"S-1-5-18",     // LocalSystem
	"S-1-5-32-544", // BUILTIN\Administrators
	"S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464", // TrustedInstaller
}

// restrictToOwner replaces inherited access with full control for the current user and LocalSystem only.
func restrictToOwner(path string, dir bool) error {
	user, err := currentUser()
	// Without the caller's identity nothing can be granted safely.
	if err != nil {
		return err
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	// LocalSystem must keep access for backup and system services, as OpenSSH expects.
	if err != nil {
		return err
	}
	inherit := uint32(windows.NO_INHERITANCE)
	// Children of a private directory start private too.
	if dir {
		inherit = windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT
	}
	entries := []windows.EXPLICIT_ACCESS{grant(user, inherit), grant(system, inherit)}
	acl, err := windows.ACLFromEntries(entries, nil)
	// A malformed list would leave the previous, broader access in place.
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION,
		user, nil, acl, nil)
}

// grant builds one full-control entry for sid.
func grant(sid *windows.SID, inherit uint32) windows.EXPLICIT_ACCESS {
	return windows.EXPLICIT_ACCESS{
		AccessPermissions: windows.GENERIC_ALL,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       inherit,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
			TrusteeValue: windows.TrusteeValueFromSID(sid),
		},
	}
}

// ownerOnly accepts access granted only to the owner, LocalSystem, Administrators or TrustedInstaller.
func ownerOnly(path string, _ os.FileInfo) (bool, error) {
	return onlyTrustedHold(path, ^uint32(0), true)
}

// protectedFromOthers accepts write-class access granted only to trusted principals.
func protectedFromOthers(path string, _ os.FileInfo, scope Scope) (bool, error) {
	rights := uint32(contentsRights)
	// Parents may let others add entries, as long as nobody else can replace ours.
	if scope == Ancestor {
		rights = ancestorRights
	}
	// The owner is trusted only when it is the person running Hostlier; otherwise anyone
	// could pre-create a folder under ProgramData and own it.
	return onlyTrustedHold(path, rights, false)
}

// onlyTrustedHold reports whether every allow entry that grants any of rights names a trusted principal.
func onlyTrustedHold(path string, rights uint32, anyOwner bool) (bool, error) {
	owner, dacl, err := readSecurity(path)
	// Unreadable or missing security information cannot prove the path is protected.
	if err != nil || dacl == nil {
		return false, err
	}
	user, err := currentUser()
	// Without the caller's identity the owner cannot be classified.
	if err != nil {
		return false, err
	}
	// An untrusted owner always retains implicit WRITE_DAC/READ_CONTROL even with a narrow DACL.
	if !anyOwner && !owner.Equals(user) && !isTrusted(owner) {
		return false, nil
	}
	trusted := trustedPrincipals(owner, user, anyOwner)
	// Walk every entry and classify who it grants rights to.
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		// An unreadable entry cannot be proven harmless.
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return false, err
		}
		// One untrusted grant is enough to fail.
		if grantsUntrusted(ace, rights, trusted) {
			return false, nil
		}
	}
	return true, nil
}

// trustedPrincipals builds the test for who may hold sensitive rights. The owner and current user
// count only when anyOwner is set, the owner is the current user, or the owner is a machine principal.
func trustedPrincipals(owner, user *windows.SID, anyOwner bool) func(*windows.SID) bool {
	ownerTrusted := anyOwner || owner.Equals(user) || isTrusted(owner)
	// Machine principals always qualify; the owner and caller only when ownerTrusted.
	return func(sid *windows.SID) bool {
		return isTrusted(sid) || (ownerTrusted && (sid.Equals(owner) || sid.Equals(user)))
	}
}

// readSecurity returns the owner and DACL of path; a nil DACL means everyone has full access.
func readSecurity(path string) (*windows.SID, *windows.ACL, error) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	// Unreadable security information cannot prove the path is protected.
	if err != nil {
		return nil, nil, err
	}
	owner, _, err := sd.Owner()
	// A descriptor without an owner cannot be reasoned about.
	if err != nil || owner == nil {
		return nil, nil, windows.ERROR_INVALID_SECURITY_DESCR
	}
	dacl, _, err := sd.DACL()
	// A missing DACL is reported as nil so callers fail closed.
	if err != nil {
		return nil, nil, err
	}
	return owner, dacl, nil
}

// grantsUntrusted reports whether one ACE gives any of rights to a principal outside trusted.
func grantsUntrusted(ace *windows.ACCESS_ALLOWED_ACE, rights uint32, trusted func(*windows.SID) bool) bool {
	// Entries that apply only to future children, and deny entries, grant nothing here.
	if ace.Header.AceFlags&inheritOnlyACE != 0 || ace.Header.AceType == accessDeniedACEType {
		return false
	}
	// Unknown allow types (object or callback entries) are treated as untrusted grants.
	if ace.Header.AceType != accessAllowedACEType {
		return true
	}
	// Entries that grant none of the rights in question are irrelevant.
	if uint32(ace.Mask)&rights == 0 {
		return false
	}
	return !trusted((*windows.SID)(unsafe.Pointer(&ace.SidStart)))
}

// isTrusted reports whether sid is one of the machine-wide trusted principals.
func isTrusted(sid *windows.SID) bool {
	text := sid.String()
	// Compare string forms; the list is short and fixed.
	for _, trusted := range trustedSIDs {
		// Any match is enough.
		if text == trusted {
			return true
		}
	}
	return false
}

// currentUser returns the SID of the user running this process.
func currentUser() (*windows.SID, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	// The process token is always readable by the process itself.
	if err != nil {
		return nil, err
	}
	return user.User.Sid.Copy()
}

// executable accepts regular files; Windows has no execute bit, and callers verify the PE header separately.
func executable(info os.FileInfo) bool {
	return info.Mode().IsRegular()
}
