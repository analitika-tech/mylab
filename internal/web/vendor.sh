#!/bin/sh
# Download the web UI's vendored files from npm, check each package against
# its pin, and copy the files that internal/web embeds (DESIGN §13). "make
# web-vendor" runs it. Run it after changing a pin or the list of icons, and
# commit what it changes.
#
# Each package is pinned by its version and its integrity, which
# "npm view <package>@<version> dist.integrity" prints. To upgrade one,
# change both.
set -eu

tailwind='@tailwindcss/browser 4.3.5 sha512-jm+efl1BzNaCMLSd1gSApQjaXYbuiwUtJLVPA2JVEZqN1MluOlZLR2LVnWvokY9B6Di1uJKq4SGMS/rupr0kbg=='
plex_sans='@ibm/plex-sans 2.0.0 sha512-iGvuyYd1nBw5ojlspC+uMKvQNd1rlbPR4LX9bzn6KsnXULPemANYmHyZPlrDGDBWaJb84crU/A4rNoH5dl3/Wg=='
plex_mono='@ibm/plex-mono 2.5.0 sha512-STBJIPxPomOYPmBMO7z5TKPJUotAF9u3gAUumTqVgwgrAO+K4FRNh0MlhsoJjKhJKsMbBJR10/bk4inkj/wc1w=='
carbon_icons='@carbon/icons 11.93.0 sha512-4bHefe+RadNACGH3cZuW6e8p6jOEHLV3K1SYn2LfJXXhwI9fHCQKB8n7jN/N9tFXeBier/3xU+ZQi45Ua04Oag=='
htmx='htmx.org 2.0.11 sha512-Thx/WtpeOQqSrqBCw/A1cwGJGg4UrVa3+sW0GmrM3p4gJgO89ecH4qtbnyzDDWFvBTqjnIMCgELTNt636dtamA=='
htmx_sse='htmx-ext-sse 2.2.4 sha512-LJmxVhykyflBWgh5PvbRidcyuqMHlgfajmmzumvKctv9puvsufeH6OaejSMZTNTnEI8O2wXXn4ZZtBdpEMqmEQ=='
# xterm.js and its fit addon, which a container session's terminal loads
# (UI-26): their ES modules, which import nothing, as they ship.
xterm='@xterm/xterm 6.0.0 sha512-TQwDdQGtwwDt+2cgKDLn0IRaSxYu1tSUjgKarSDkUM0ZNiSRXFpjxEsvc/Zgc5kq5omJ+V0a8/kIM2WD3sMOYg=='
xterm_fit='@xterm/addon-fit 0.11.0 sha512-jYcgT6xtVYhnhgxh3QgYDnnNMYTcf8ElbxxFzX0IZo+vabQqSPAjC3c1wJrKB5E19VwQei89QCiZZP86DCPF7g=='

# CodeMirror 6, its YAML language, and every package that they import, each
# once, as one per line: the code editor's bundle (static/vendor/codemirror.js)
# is built from them. Their versions must satisfy each other's dependencies,
# which "npm view <package>@<version> dependencies" prints.
codemirror='
@codemirror/autocomplete 6.20.4 sha512-yF8RhOf2SXlg00+qtupzLhrglcas61boqaONiNcbPIebHCpJocpqTBA6dyrtUrQO47hqyTdeob/3XnYilT7TaQ==
@codemirror/commands 6.11.1 sha512-O/4hG3SC1YwcmQ0d2UVNDs+AsaNWd1iHVxbTeEBuqH+6bExAiPK3iS/BvpY6rZGURALv4ZD3sIgcCmRvw3ehBg==
@codemirror/lang-yaml 6.1.3 sha512-AZ8DJBuXGVHybpBQhmZtgew5//4hv3tdkXnr3vDmOUMJRuB6vn/uuwtmTOTlqEaQFg3hQSVeA90NmvIQyUV6FQ==
@codemirror/language 6.13.1 sha512-zfvU2r3TyylQLMj/te+5CnQ0rSqZi8B1oTCBbQkagcLW4Xc6imab6qN+pEJhsuNOLaJqiRyBXp9UhWA1DhVvDw==
@codemirror/lint 6.9.8 sha512-qNvtcE73xUto/D1RvtgSRI4A1Hg8ekxlvtZpjHpdpisLBnhyu82EUEJMEgaxkjuQCA8vqnrylENWKOsEDCOHcw==
@codemirror/search 6.7.2 sha512-gUYkYhT2+n/+VGZ+8EzE5WFkYZUZYm1VOKDudIsNqh42uRVQJ0a6Yss9sdKT3MeOYfuL1N6AZA57oza0Oyr0LA==
@codemirror/state 6.7.6 sha512-kAz+AncRtKuIknedxT1bq4XwXv4UowhbkHU1myPrtVb/jZtImWuV5BXzv5vK6i3kYACsdiZiQKFQQ5Mq7elW8w==
@codemirror/streamparser 6.0.0 sha512-JTFPF6xrfjt0mnfGPgzcLiMwYmvIyNaoizp8BYzv8FE8KrT6GBGDZ190rtt+O7Wke3gG/MFHyiY9YGNeimof4w==
@codemirror/view 6.43.15 sha512-HHsfpqFeHyXLs983pSRe38Xajs0vFWZQ2BuX0m7Ki8w3jZ5iD8cuR3lBz2/5/X53Dhf32SBHKh6rtSTB6tKeGw==
@lezer/common 1.5.6 sha512-NZxu3q49ck+YYbEJPuIPIyFP37XneBvzPIarBHEXBLBVfkZqQieZ/Y2boYnGNYtmjpOZLnAKs/lwqtmDpi365w==
@lezer/highlight 1.2.5 sha512-O1GMVKgtf5YspFaRzpmqkVgMtIk2HG9uMAbH6wdAIdNh3TVzCsch/+cRi+6l2//UGDKe6NB9BW3cvuR5ezMQ0w==
@lezer/lr 1.4.12 sha512-On9HU4oMMiHPMkQDgoTnGahjgG5n/MkN38CgG77sMraKLL+3JBbeQNi1FcCXV9QRqwF9/BUXP3caHyJC1fBOTQ==
@lezer/yaml 1.0.4 sha512-2lrrHqxalACEbxIbsjhqGpSW8kWpUKuY6RHgnSAFZa6qK62wvnPxA8hGOwOoDbwHcOFs5M4o27mjGu+P7TvBmw==
@marijn/find-cluster-break 1.0.4 sha512-Wy0V7+SGUjnF9/TkiM1hKVDPj7jKXduPNboMVtHTA8dySMURWqfg/JZ9E2Sq8JgSJmkl7k7Qe9FLeMSrSraWmQ==
crelt 1.0.7 sha512-aK6BbWfhf4U/wCcLHKPJl/xa6VkVstRaPywWtMKGwuOLc/wZTyQYuoxgvZnNsBvv7Kg3YTBQYYBCggcviQczuA==
style-mod 4.1.5 sha512-WQ2llCZa9sZSkJA+aOwpg5DkfbAXFKGh//t3MRTBeruFiSBC+GXUmbBzrw3bXyboCWAbtCW9InDfBsXrRD/rAg==
w3c-keyname 2.2.8 sha512-dpojBhNsCNN7T82Tm7k26A6G9ML3NkhDsnw9n/eoxSRlVBB4CEtIQ/KTCLI2Fwf3ataSXRhYFkQi3SlnFwPvPQ==
'

# esbuild bundles CodeMirror. It's a Go program, so "go run" builds the
# pinned version, which the Go checksum database checks, and the UI still
# needs no Node.
esbuild='github.com/evanw/esbuild/cmd/esbuild@v0.28.1'

# The fonts: Latin1 and Latin2 of each style that the UI uses. fonts.css
# declares each file with its unicode-range.
sans_fonts='IBMPlexSans-Regular IBMPlexSans-SemiBold'
mono_fonts='IBMPlexMono-Regular'
subsets='Latin1 Latin2'

# The icons, each as <size>/<name>: Carbon draws some icons for 16px, and the
# others for 32px, which scale. icons.go names each one.
icons='
16/checkmark--filled
16/chevron--down
16/chevron--sort
16/error--filled
16/settings
16/user--avatar
16/warning--filled
32/api--key
32/bare-metal-server
32/book
32/branch
32/checkmark
32/close
32/color-palette
32/container-registry
32/copy
32/dashboard
32/edge-node
32/folders
32/group
32/information--filled
32/launch
32/layers
32/network--4
32/notebook
32/parameter
32/password
32/pending--filled
32/recently-viewed
32/report
32/run
32/script
32/subtract--alt
32/terminal
32/user--follow
32/user--multiple
32/user--role
32/warning--alt--filled
32/webhook
'

web=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# fetch <package> <version> <integrity> [dir] downloads the package, checks
# it, and extracts it into dir, or $tmp/<name>, where name is the package's
# name without its scope. The package's files are in dir/package.
fetch() {
	name=${1##*/}
	dir=${4:-$tmp/$name}
	curl -fsSL -o "$tmp/$name.tgz" "https://registry.npmjs.org/$1/-/$name-$2.tgz"
	got="sha512-$(openssl dgst -sha512 -binary "$tmp/$name.tgz" | openssl base64 -A)"
	if [ "$got" != "$3" ]; then
		echo >&2 "web-vendor: $1@$2 has the integrity $got, not the pinned $3"
		exit 1
	fi
	mkdir -p "$dir"
	tar -xzf "$tmp/$name.tgz" -C "$dir"
	rm "$tmp/$name.tgz"
	echo "$1@$2: integrity OK"
}

# Each pin splits into the three arguments of fetch.
fetch $tailwind
fetch $plex_sans
fetch $plex_mono
fetch $carbon_icons
fetch $htmx
fetch $htmx_sse
fetch $xterm
fetch $xterm_fit

mkdir -p "$web/static/vendor" "$web/static/fonts" "$web/icons"

cp "$tmp/browser/package/dist/index.global.js" "$web/static/vendor/tailwindcss-browser.js"
cp "$tmp/browser/package/LICENSE" "$web/static/vendor/tailwindcss-browser-LICENSE.txt"

for f in $sans_fonts; do
	for s in $subsets; do
		cp "$tmp/plex-sans/package/fonts/split/woff2/$f-$s.woff2" "$web/static/fonts/"
	done
done
for f in $mono_fonts; do
	for s in $subsets; do
		cp "$tmp/plex-mono/package/fonts/split/woff2/$f-$s.woff2" "$web/static/fonts/"
	done
done
# Both families have the same license, so one copy sits beside the fonts.
if ! cmp -s "$tmp/plex-sans/package/LICENSE.txt" "$tmp/plex-mono/package/LICENSE.txt"; then
	echo >&2 'web-vendor: IBM Plex Sans and IBM Plex Mono have different licenses; keep both'
	exit 1
fi
cp "$tmp/plex-sans/package/LICENSE.txt" "$web/static/fonts/OFL.txt"

# Each icon loses its inner paths, which Carbon draws transparent for its
# two-color variants, and the tabs in its path data.
rm -f "$web"/icons/*.svg
for i in $icons; do
	sed -e 's|<path[^>]*data-icon-path="inner-path"[^>]*/>||g' "$tmp/icons/package/svg/$i.svg" |
		tr '\t' ' ' >"$web/icons/${i#*/}.svg"
done
# Pages inline the icons, so their license is served with the static files.
cp "$tmp/icons/package/LICENSE" "$web/static/vendor/carbon-icons-LICENSE.txt"

# htmx and its SSE extension, which live pages load (DESIGN §13), each
# minified as its package ships it, with its license.
cp "$tmp/htmx.org/package/dist/htmx.min.js" "$web/static/vendor/htmx.min.js"
cp "$tmp/htmx.org/package/LICENSE" "$web/static/vendor/htmx-LICENSE.txt"
cp "$tmp/htmx-ext-sse/package/dist/sse.min.js" "$web/static/vendor/htmx-ext-sse.min.js"
cp "$tmp/htmx-ext-sse/package/LICENSE" "$web/static/vendor/htmx-ext-sse-LICENSE.txt"

# xterm.js and its fit addon, each as its package's ES module, without the
# comment that names its source map, which isn't served, and xterm.js's
# stylesheet, each with its license.
sed -e '/^\/\/# sourceMappingURL=/d' "$tmp/xterm/package/lib/xterm.mjs" >"$web/static/vendor/xterm.js"
cp "$tmp/xterm/package/css/xterm.css" "$web/static/vendor/xterm.css"
cp "$tmp/xterm/package/LICENSE" "$web/static/vendor/xterm-LICENSE.txt"
sed -e '/^\/\/# sourceMappingURL=/d' "$tmp/addon-fit/package/lib/addon-fit.mjs" >"$web/static/vendor/xterm-addon-fit.js"
cp "$tmp/addon-fit/package/LICENSE" "$web/static/vendor/xterm-addon-fit-LICENSE.txt"

# CodeMirror's packages go into a node_modules of their own, which only the
# bundle's entry, codemirror.js, sees, and esbuild bundles them into one ES
# module. Their licenses go into one file, each under its package's name.
bundle="$tmp/codemirror"
licenses="$web/static/vendor/codemirror-LICENSE.txt"
mkdir -p "$bundle/node_modules"
: >"$licenses"
echo "$codemirror" | while read -r pkg version integrity; do
	[ -n "$pkg" ] || continue
	fetch "$pkg" "$version" "$integrity" "$bundle/x"
	mkdir -p "$bundle/node_modules/$pkg"
	mv "$bundle/x/package"/* "$bundle/node_modules/$pkg/"
	rm -rf "$bundle/x"
	license=$(ls "$bundle/node_modules/$pkg" | grep -E '^LICEN[CS]E' | head -n 1)
	if [ -z "$license" ]; then
		echo >&2 "web-vendor: $pkg@$version has no license file"
		exit 1
	fi
	printf '%s %s\n\n' "$pkg" "$version" >>"$licenses"
	cat "$bundle/node_modules/$pkg/$license" >>"$licenses"
	printf '\n\n' >>"$licenses"
done
cp "$web/codemirror.js" "$bundle/entry.js"
(cd "$bundle" && go run "$esbuild" entry.js --bundle --format=esm --target=es2020 --minify \
	--legal-comments=none --log-level=warning --outfile="$web/static/vendor/codemirror.js")
echo "codemirror: bundled into static/vendor/codemirror.js"

# cp keeps the packages' modes, and some mark text files executable.
chmod 644 "$web"/static/vendor/* "$web"/static/fonts/* "$web"/icons/*.svg

echo "web-vendor: updated $web"
