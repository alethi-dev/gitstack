package storagecore

import "golang.org/x/sys/unix"

// bootID is the kernel's id of this boot of the machine.
func bootID() string {
	id, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return ""
	}
	return id
}
