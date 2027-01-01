#!/bin/sh
# Makes and pushes two versions of the platform's image that don't start, for
# the real updates (smoke.sh): BREAKS migrates the database past what any other
# version knows, and stops, and NEVER_WELL runs, and never says that it's ready.
#
# Usage: broken-images.sh REPOSITORY VERSION BREAKS NEVER_WELL
set -eu
repository=$1 version=$2 breaks=$3 never_well=$4
work=$(mktemp -d)
trap 'rm -rf "${work:?}"' EXIT
cat >"$work/breaks" <<'END'
#!/bin/sh
/opt/ansible/bin/python3 -c '
import sqlite3
database = sqlite3.connect("/var/lib/mylab/mylab.db")
database.execute("ALTER TABLE users RENAME TO people")
database.execute("INSERT INTO goose_db_version (version_id, is_applied) VALUES (99999, 1)")
database.commit()' 2>/dev/null
echo "migrated, and then it broke"
exit 1
END
cat >"$work/Dockerfile" <<END
FROM $repository:$version AS breaks
LABEL org.opencontainers.image.version="$breaks"
COPY --chmod=0755 breaks /usr/local/bin/breaks
ENTRYPOINT ["/usr/local/bin/breaks"]
FROM $repository:$version AS never_well
LABEL org.opencontainers.image.version="$never_well"
HEALTHCHECK --interval=1s --retries=3 CMD ["sh", "-c", "echo not ready: GET /readyz answered 503; exit 1"]
END
for target in breaks never_well; do
	tag=$breaks
	[ "$target" = breaks ] || tag=$never_well
	docker build --quiet --target "$target" -t "$repository:$tag" "$work"
	docker push --quiet "$repository:$tag"
	docker image rm "$repository:$tag"
done
