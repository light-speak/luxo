"""Own the containers for a single comparison run."""

from contextlib import contextmanager
import json
from secrets import token_hex
import socket
import subprocess
import time


def docker(*arguments, **kwargs):
    return subprocess.check_output(["docker", *arguments], text=True, timeout=60, **kwargs).strip()


def local_port(container, port):
    address = docker("port", container, f"{port}/tcp")
    host, number = address.rsplit(":", 1)
    if host != "127.0.0.1":
        raise RuntimeError(f"expected one loopback port for {container}: {address}")
    return int(number)


def wait_port(port):
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=.25):
                return
        except OSError:
            time.sleep(.2)
    raise TimeoutError(f"no server on loopback port {port}")


@contextmanager
def containers(label):
    # The random scope and Docker IDs keep cleanup local to this invocation.
    owner = token_hex(8)
    owned = []

    def start(role, *arguments):
        name = f"luxo-compare-{label}-{owner}-{role}"
        owned.append(name)
        return docker("run", "-d", "--pull=never", "--name", name,
                      "--label", f"luxo.compare.run={owner}", *arguments)

    try:
        yield start
    finally:
        errors = []
        for name in reversed(owned):
            try:
                ids = docker("ps", "-aq", "--no-trunc",
                             "--filter", f"name=^/{name}$", "--filter", f"label=luxo.compare.run={owner}")
                if ids:
                    docker("rm", "-fv", *ids.splitlines())
            except (OSError, subprocess.SubprocessError) as error:
                errors.append(str(error))
        if errors:
            raise RuntimeError("container cleanup failed: " + "; ".join(errors))


def pinned_image(reference):
    images = json.loads(docker("image", "inspect", reference))
    if len(images) != 1 or not images[0]["Id"].startswith("sha256:"):
        raise RuntimeError(f"expected one immutable image for {reference}")
    return images[0]
