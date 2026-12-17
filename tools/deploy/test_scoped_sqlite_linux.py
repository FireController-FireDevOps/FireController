import errno
import signal
import time
import unittest

from scoped_sqlite_linux import ScopeRefused, observe_capacity_stop


class FakeOS:
    def __init__(self, *events):
        self.events = iter(events)

    def resume(self):
        pass

    def wait(self, _deadline):
        return signal.SIGTRAP | 0x80

    def info(self):
        return next(self.events)


class LinuxFixtureObserverTest(unittest.TestCase):
    def test_only_exact_paired_kernel_write_is_emitted(self):
        fds = []
        def pin(fd):
            fds.append(fd)
            return 3, 4
        opts = dict(tid=42, birth=7, check_identity=lambda: None,
                    pin_descriptor=pin, deadline=time.monotonic()+3)
        fake = FakeOS(("entry", 285, 8), ("exit", -errno.ENOSPC, 1),
                      ("entry", 18, 9), ("exit", -errno.ENOSPC, 1))
        event = observe_capacity_stop(fake, **opts)
        self.assertEqual((event.pid, event.process_start, event.descriptor_inode,
                          event.syscall, event.error), (42, 7, 4, "pwrite64", errno.ENOSPC))
        self.assertEqual(fds, [9])
        with self.assertRaisesRegex(ScopeRefused, "unpaired"):
            observe_capacity_stop(FakeOS(("exit", -errno.ENOSPC, 1)), **opts)
