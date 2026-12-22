package offsite

import "syscall"

// dieWithParent stops rclone when a hard kill leaves this process no chance to
// cancel it.
func dieWithParent(attr *syscall.SysProcAttr) { attr.Pdeathsig = syscall.SIGKILL }
