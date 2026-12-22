"""Read-only, no-follow file access shared by the installation checks."""
import os
from pathlib import PurePosixPath
import stat

class Invalid(ValueError): pass

def absolute(value):
    if not isinstance(value,str): raise Invalid('canonical absolute path required')
    p=PurePosixPath(value)
    if not p.is_absolute() or str(p)!=value or '..' in p.parts: raise Invalid('canonical absolute path required')
    return p

def open_directory(value):
    p=absolute(value)
    fd=os.open('/',os.O_RDONLY|os.O_DIRECTORY)
    try:
        for part in p.parts[1:]:
            child=os.open(part,os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW,dir_fd=fd)
            os.close(fd);fd=child
        return fd
    except BaseException:
        os.close(fd);raise

def identity(st):
    return (st.st_dev,st.st_ino,st.st_size,st.st_mtime_ns,st.st_ctime_ns,st.st_uid,st.st_gid,st.st_mode)

def read_file(fd,name,limit):
    source=os.open(name,os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK,dir_fd=fd)
    try:
        before=os.fstat(source)
        if not stat.S_ISREG(before.st_mode) or before.st_size>limit: raise Invalid('bounded regular package file required')
        out=bytearray()
        while len(out)<=limit:
            part=os.read(source,min(65536,limit+1-len(out)))
            if not part:break
            out.extend(part)
        if len(out)>limit or identity(before)!=identity(os.fstat(source)): raise Invalid('package file changed or exceeded limit')
        return bytes(out),identity(before)
    finally:os.close(source)
