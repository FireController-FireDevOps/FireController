/* Private launcher candidate. Mount admission and lifecycle receipts live in
 * the trusted parent; this applies an irreversible Linux file-write scope.
 * It is not a general hostile-process sandbox. */
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <linux/landlock.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/prctl.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <unistd.h>

static void refuse(const char *why) {
    perror(why);
    _exit(125);
}

int main(int argc, char **argv) {
    char *end;
    long lease = -1;
    if (argc == 2 && !strcmp(argv[1], "--probe")) {
        if (getuid() == 0 || geteuid() == 0) {
            errno = EPERM;
            refuse("unprivileged rehearsal account required");
        }
        if (syscall(SYS_landlock_create_ruleset, NULL, 0, LANDLOCK_CREATE_RULESET_VERSION) < 5) {
            errno = ENOTSUP;
            refuse("Landlock ABI 5 required");
        }
        return 0;
    }
    if (argc < 4 || argv[1][0] != '/' || argv[3][0] != '/') {
        errno = EINVAL;
        refuse("usage: rehearsal-write-scope ROOT LEASE_FD|- EXEC [ARG...]");
    }
    if (getuid() == 0 || geteuid() == 0) {
        errno = EPERM;
        refuse("unprivileged rehearsal account required");
    }
    if (argv[2][0] != '-' || argv[2][1] != '\0') {
        const char *identity = getenv("FC_ARTIFACT_LEASE_IDENTITY");
        size_t digits = strspn(argv[2], "0123456789");
        if (digits == 0 || digits > 10 || argv[2][digits] != '\0') {
            errno = EINVAL;
            refuse("invalid rehearsal lease");
        }
        errno = 0;
        lease = strtol(argv[2], &end, 10);
        if (errno || end == argv[2] || *end || lease < 3 || lease > 1048575 || !identity) {
            errno = EINVAL;
            refuse("invalid rehearsal lease");
        }
        struct stat st;
        int mode = fcntl((int)lease, F_GETFL);
        if (mode < 0 || (mode & O_PATH) || (mode & O_ACCMODE) != O_RDONLY || fstat((int)lease, &st)
                || !S_ISREG(st.st_mode) || fcntl((int)lease, F_SETFD, 0)) {
            errno = EPERM;
            refuse("read-only rehearsal lease required");
        }
    }
    /* Enforced even when the child is trusted. IOCTL_DEV was added with ABI 5. */
    long abi = syscall(SYS_landlock_create_ruleset, NULL, 0, LANDLOCK_CREATE_RULESET_VERSION);
    if (abi < 5) {
        errno = ENOTSUP;
        refuse("Landlock ABI 5 required");
    }
    int root = open(argv[1], O_PATH | O_NOFOLLOW | O_DIRECTORY | O_CLOEXEC);
    if (root == -1) refuse("open rehearsal write root");
    struct landlock_ruleset_attr rules = { .handled_access_fs =
        LANDLOCK_ACCESS_FS_WRITE_FILE | LANDLOCK_ACCESS_FS_REMOVE_DIR |
        LANDLOCK_ACCESS_FS_REMOVE_FILE | LANDLOCK_ACCESS_FS_MAKE_CHAR |
        LANDLOCK_ACCESS_FS_MAKE_DIR | LANDLOCK_ACCESS_FS_MAKE_REG |
        LANDLOCK_ACCESS_FS_MAKE_SOCK | LANDLOCK_ACCESS_FS_MAKE_FIFO |
        LANDLOCK_ACCESS_FS_MAKE_BLOCK | LANDLOCK_ACCESS_FS_MAKE_SYM |
        LANDLOCK_ACCESS_FS_REFER | LANDLOCK_ACCESS_FS_TRUNCATE |
        (1ULL << 15) /* LANDLOCK_ACCESS_FS_IOCTL_DEV */
    };
    int rs = syscall(SYS_landlock_create_ruleset, &rules, sizeof rules, 0);
    if (rs == -1) refuse("create rehearsal write scope");
    struct landlock_path_beneath_attr path = { .allowed_access =
        LANDLOCK_ACCESS_FS_WRITE_FILE | LANDLOCK_ACCESS_FS_REMOVE_DIR |
        LANDLOCK_ACCESS_FS_REMOVE_FILE | LANDLOCK_ACCESS_FS_MAKE_DIR |
        LANDLOCK_ACCESS_FS_MAKE_REG | LANDLOCK_ACCESS_FS_MAKE_SYM |
        LANDLOCK_ACCESS_FS_REFER | LANDLOCK_ACCESS_FS_TRUNCATE
    };
    /* A supervised chroot can contain separately mounted /dev and /proc.
     * Never grant the chroot root itself. The trusted parent owns fresh,
     * ordinary child directories under the verified dedicated mount. */
    const char *children[] = {"data", "tmp", "output"};
    for (unsigned i = 0; i < sizeof children / sizeof children[0]; ++i) {
        int scope = openat(root, children[i], O_PATH | O_DIRECTORY | O_CLOEXEC | O_NOFOLLOW);
        if (scope == -1) refuse("open qualified mutable child");
        struct stat child, parent;
        if (fstat(scope, &child) || fstat(root, &parent) || child.st_dev != parent.st_dev
                || child.st_uid != geteuid() || (child.st_mode & 0777) != 0700) {
            errno = EPERM;
            refuse("private mutable child on the rehearsal filesystem required");
        }
        path.parent_fd = scope;
        if (syscall(SYS_landlock_add_rule, rs, LANDLOCK_RULE_PATH_BENEATH, &path, 0))
            refuse("install rehearsal write scope");
        close(scope);
    }
    if (prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0)
            || syscall(SYS_landlock_restrict_self, rs, 0))
        refuse("enforce rehearsal write scope");
    close(rs);
    close(root);
    if (lease < 0) {
        if (syscall(SYS_close_range, 3U, ~0U, 0)) refuse("close inherited files");
    } else {
        if ((lease > 3 && syscall(SYS_close_range, 3U, (unsigned)lease - 1, 0))
                || syscall(SYS_close_range, (unsigned)lease + 1, ~0U, 0))
            refuse("close inherited files");
    }
    /* Build a minimal environment with a bounded TMPDIR instead of
     * inheriting process-wide SQLite settings. */
    char *tmp;
    if (asprintf(&tmp, "%s%stmp", argv[1], argv[1][1] == '\0' ? "" : "/") < 0)
        refuse("build temp path");
    const char *name = lease < 0 ? NULL : getenv("FC_ARTIFACT_LEASE_IDENTITY");
    char *identity = name ? strdup(name) : NULL;
    if ((name && !identity) || clearenv() || setenv("TMPDIR", tmp, 1)
            || setenv("SQLITE_TMPDIR", tmp, 1) || setenv("LC_ALL", "C", 1)
            || (lease >= 0 && (setenv("FC_ARTIFACT_LEASE_FD", argv[2], 1)
                               || setenv("FC_ARTIFACT_LEASE_IDENTITY", identity, 1))))
        refuse("prepare controlled runner environment");
    execv(argv[3], argv + 3);
    refuse("exec rehearsal runner");
}
