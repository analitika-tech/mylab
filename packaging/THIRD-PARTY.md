# What myLab's images carry beside myLab

myLab is under the GNU Affero General Public License, version 3 (`LICENSE`), and `NOTICE` lists the Go modules that its binaries link, with their licences. This file is about the rest: what the images carry that isn't Go code, each part under its own licence. They're in `/usr/share/doc/mylab/` in both images, with `LICENSE` and `NOTICE`.

## The web UI's files, in `mylab-master`

The master's binary embeds the web UI's scripts, styles, icons and fonts. Their licences are in `/usr/share/doc/mylab/web/` in the platform image, and in `internal/web/static/` in the source. `internal/web/vendor.sh` pins their versions.

| What | Licence |
|---|---|
| Tailwind CSS's browser build | MIT |
| htmx, and its SSE extension | 0BSD |
| CodeMirror's packages | MIT |
| xterm.js, and its fit add-on | MIT |
| IBM's Carbon icons | Apache-2.0 |
| IBM Plex Sans and Mono | OFL-1.1 (`IBM-Plex-OFL.txt`) |

## Ansible, in the platform image

The platform image runs playbooks with Ansible, which it carries in `/opt/ansible`. Ansible is a separate program: the master runs it as a process and doesn't link it. These parts are under their own licences, and each keeps its licence beside it in the image: the Python packages in their `*.dist-info` directories, the collections in their own directories.

| What | Licence | Its source |
|---|---|---|
| ansible-core | GPL-3.0-or-later | [PyPI](https://pypi.org/project/ansible-core/), [GitHub](https://github.com/ansible/ansible) |
| The collections community.general, community.docker, ansible.posix and community.library_inventory_filtering_v1 | GPL-3.0-or-later, some files under other licences that their headers name | [Galaxy](https://galaxy.ansible.com/), each collection's repository |
| Jinja2, MarkupSafe, pycparser | BSD-3-Clause | PyPI |
| cryptography | Apache-2.0 or BSD-3-Clause | PyPI |
| packaging | Apache-2.0 or BSD-2-Clause | PyPI |
| cffi, PyYAML, pip | MIT | PyPI |
| resolvelib | ISC | PyPI |

`build/ansible/requirements.txt` and `build/ansible/requirements.yml`, in myLab's source, pin the exact versions. The Python packages are installed as their authors published them on PyPI, and the collections as they're published on Galaxy: their sources are there, at those versions. ansible-core is Python, so its source is in the image too.

## The operating system

The platform image is built on Debian 13 (`debian:trixie-slim`), with the packages that `build/master.Dockerfile` installs: ca-certificates, openssh-client and python3, and what they depend on. Each package's licence is in `/usr/share/doc/<package>/copyright`, and its source is in Debian's archive, such as through `apt-get source <package>` or [sources.debian.org](https://sources.debian.org/).

The worker's image carries nothing of Debian's but its bundle of CA certificates, `/etc/ssl/certs/ca-certificates.crt`, from Debian's ca-certificates, which is Mozilla's list of CAs under MPL-2.0.
