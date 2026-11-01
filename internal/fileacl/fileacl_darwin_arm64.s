// The libc trampolines for fileacl_darwin.go, in x/sys/unix's form
// (unix/zsyscall_darwin_*.s), as internal/launchd has them.

#include "textflag.h"

TEXT libc_acl_get_fd_trampoline<>(SB),NOSPLIT,$0-0
	JMP	fileacl_libc_acl_get_fd(SB)
GLOBL	·libc_acl_get_fd_trampoline_addr(SB), RODATA, $8
DATA	·libc_acl_get_fd_trampoline_addr(SB)/8, $libc_acl_get_fd_trampoline<>(SB)

TEXT libc_acl_get_entry_trampoline<>(SB),NOSPLIT,$0-0
	JMP	fileacl_libc_acl_get_entry(SB)
GLOBL	·libc_acl_get_entry_trampoline_addr(SB), RODATA, $8
DATA	·libc_acl_get_entry_trampoline_addr(SB)/8, $libc_acl_get_entry_trampoline<>(SB)

TEXT libc_acl_free_trampoline<>(SB),NOSPLIT,$0-0
	JMP	fileacl_libc_acl_free(SB)
GLOBL	·libc_acl_free_trampoline_addr(SB), RODATA, $8
DATA	·libc_acl_free_trampoline_addr(SB)/8, $libc_acl_free_trampoline<>(SB)
