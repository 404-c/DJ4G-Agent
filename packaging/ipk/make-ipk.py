#!/usr/bin/env python3
"""把 debian-binary / control.tar.gz / data.tar.gz 打成 ipk（ar 归档）"""
import sys
import time

MAGIC = b"!<arch>\n"


def add(f, name, data):
    hdr = "%s%-12d%-6d%-6d%-8o%-10d`\n" % (
        name.ljust(16), int(time.time()), 0, 0, 0o644, len(data))
    f.write(hdr.encode())
    f.write(data)
    if len(data) % 2:
        f.write(b"\n")


def main():
    if len(sys.argv) != 5:
        sys.exit("usage: make-ipk.py <out.ipk> <debian-binary> <control.tar.gz> <data.tar.gz>")
    out, deb, ctrl, data = sys.argv[1:]
    with open(out, "wb") as f:
        f.write(MAGIC)
        add(f, "debian-binary", open(deb, "rb").read())
        add(f, "control.tar.gz", open(ctrl, "rb").read())
        add(f, "data.tar.gz", open(data, "rb").read())
    print(out)


if __name__ == "__main__":
    main()
