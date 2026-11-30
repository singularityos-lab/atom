import socket
import struct
import sys


def exchange(path, body):
    s = socket.socket(socket.AF_UNIX)
    s.settimeout(20)
    s.connect(path)
    data = body.encode()
    s.sendall(struct.pack(">I", len(data)) + data)
    got = b""
    while len(got) < 4:
        part = s.recv(4 - len(got))
        if not part:
            return "EOF"
        got += part
    size = struct.unpack(">I", got)[0]
    reply = b""
    while len(reply) < size:
        part = s.recv(size - len(reply))
        if not part:
            return "SHORT"
        reply += part
    return reply.decode()


import subprocess

for line in open(sys.argv[2], encoding="utf-8").read().splitlines():
    if line.startswith("!"):
        done = subprocess.run(line[1:], shell=True, capture_output=True, text=True)
        print(line + " => " + " ".join((done.stdout + done.stderr).split()), flush=True)
        continue
    print(line + " -> " + exchange(sys.argv[1], line), flush=True)
