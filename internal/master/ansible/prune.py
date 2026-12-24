# Deletes the Python packages in a directory that nothing needs any more: the
# first argument is the directory, and the others are the packages that were
# asked for. A package is needed when it was asked for, or when one that's
# needed requires it, with the markers of this Python and platform.
#
# It reads the packages' metadata, and never imports or runs a package.
import os
import sys
from importlib.metadata import distributions

from packaging.requirements import Requirement
from packaging.utils import canonicalize_name

root = os.path.realpath(sys.argv[1])
found = {canonicalize_name(d.metadata["Name"]): d for d in distributions(path=[root])}


def files(dist):
    # A wheel writes its own list of files, which might name any path.
    for f in dist.files or []:
        path = os.path.normpath(os.path.join(root, str(f)))
        if path.startswith(root + os.sep):
            yield path


seen, queue = set(), [(canonicalize_name(name), frozenset()) for name in sys.argv[2:]]
while queue:
    item = queue.pop()
    name, extras = item
    if item in seen or name not in found:
        continue
    seen.add(item)
    for line in found[name].requires or []:
        r = Requirement(line)
        if r.marker is None or any(r.marker.evaluate({"extra": e}) for e in {"", *extras}):
            queue.append((canonicalize_name(r.name), frozenset(r.extras)))

needed = {name for name, _ in seen}
keep = {path for name in needed for path in files(found[name])}
for name in found.keys() - needed:
    for path in files(found[name]):
        if path not in keep and os.path.lexists(path):
            os.unlink(path)
for directory, _, _ in os.walk(root, topdown=False):
    if directory != root and not os.listdir(directory):
        os.rmdir(directory)
