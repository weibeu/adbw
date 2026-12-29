"""Runs a command in a 100x40 terminal: terminal.py <dir> <command…>
Types what arrives in <dir>/keys, records output in <dir>/screen and the exit
code in <dir>/rc."""
import fcntl, os, pty, select, struct, sys, termios

d, cmd = sys.argv[1], sys.argv[2:]
keys = os.open(f"{d}/keys", os.O_RDWR)  # both ends, so it never reports EOF
pid, term = pty.fork()
if pid == 0:
    fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 100, 0, 0))
    os.execv(cmd[0], cmd)
with open(f"{d}/screen", "wb", buffering=0) as screen:
    while True:
        for fd in select.select([term, keys], [], [])[0]:
            try:
                data = os.read(fd, 65536)
            except OSError:
                data = b""
            if fd == keys:
                os.write(term, data)
            elif data:
                screen.write(data)
            else:
                code = os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1])
                with open(f"{d}/rc", "w") as f:
                    f.write(str(code))
                sys.exit()
