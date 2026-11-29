"""Materialize the exact reviewed ZIP without embedding a Git repository in Git."""
import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import shutil
import stat
import zipfile


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def unpack(archive, checksum, destination):
    expected = checksum.read_text().split()[0]
    actual = hashlib.sha256(archive.read_bytes()).hexdigest()
    require(len(expected) == 64 and actual == expected, 'transport archive checksum mismatch')
    require(destination.is_absolute() and '.tmp' in destination.parts and not destination.exists(),
            'fresh project .tmp materialization required')
    require(destination.parent.resolve(strict=True) == destination.parent, 'transport parent is not real')
    destination.mkdir(mode=0o700)
    current = destination.stat()
    (destination/'owner.json').write_text(json.dumps(dict(purpose='dart-f-payload-transport',
        device=current.st_dev,inode=current.st_ino,uid=current.st_uid))+'\n')
    with zipfile.ZipFile(archive) as source:
        require(sum(row.file_size for row in source.infolist()) < 256*1024*1024, 'transport archive too large')
        for row in source.infolist():
            path = PurePosixPath(row.filename)
            require(path.parts and path.parts[0] == 'payload' and not path.is_absolute()
                    and '..' not in path.parts, 'unsafe transport member path')
            mode = row.external_attr >> 16
            require(not stat.S_ISLNK(mode) and (not mode or stat.S_IFMT(mode) in (0,stat.S_IFREG,stat.S_IFDIR)),
                    'transport special member rejected')
            target = destination.joinpath(*path.parts)
            if row.is_dir():
                target.mkdir(parents=True, exist_ok=True)
            else:
                target.parent.mkdir(parents=True, exist_ok=True)
                with source.open(row) as stream, target.open('xb') as out:
                    shutil.copyfileobj(stream, out)
                target.chmod(0o700 if mode & 0o111 else 0o600)


def cleanup(destination, receipt):
    require(destination.is_absolute() and '.tmp' in destination.parts and destination.resolve(strict=True) == destination,
            'unsafe transport cleanup path')
    owner=json.loads((destination/'owner.json').read_text())
    current=destination.stat()
    require(owner == dict(purpose='dart-f-payload-transport',device=current.st_dev,inode=current.st_ino,uid=current.st_uid)
            and current.st_uid == os.getuid(), 'transport ownership changed')
    require(receipt.is_absolute() and '.tmp' in receipt.parts, 'unsafe cleanup receipt path')
    shutil.rmtree(destination)
    receipt.write_text(json.dumps(dict(path=str(destination),removed=not destination.exists(),identity=owner))+'\n')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--archive', type=Path)
    parser.add_argument('--checksum', type=Path)
    parser.add_argument('--destination', type=Path, required=True)
    parser.add_argument('--cleanup-receipt', type=Path)
    args = parser.parse_args()
    if args.cleanup_receipt:
        cleanup(args.destination,args.cleanup_receipt)
    else:
        require(args.archive is not None and args.checksum is not None, 'archive and checksum required')
        unpack(args.archive,args.checksum,args.destination)
