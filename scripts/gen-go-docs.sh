#!/usr/bin/env bash

set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
output_dir="${repo_root}/docs/go"
generated_dir="$(mktemp -d)"
trap 'rm -rf "${generated_dir}"' EXIT

mapfile -t packages < <(
  cd "${repo_root}"
  go list ./pkg/... ./providers/... | grep -v '/internal/'
)

render_url() {
  local url="$1"
  (
    cd "${repo_root}"
    go tool godoc -url="${url}"
  ) | sed '1{/^using module mode; GOMOD=/d;}'
}

rewrite_html() {
  perl -0pe '
    s{href="/lib/godoc/style\.css"}{href="assets/style.css"}g;
    s{src="/lib/godoc/jquery\.js"}{src="assets/jquery.js"}g;
    s{src="/lib/godoc/godocs\.js"}{src="assets/godocs.js"}g;
    s{<form method="GET" action="/search">.*?</form>}{}s;
    s{href="/pkg/"}{href="index.html"}g;
    s{<div class="top-heading" id="heading-wide"><a href="index\.html">Go Documentation Server</a></div>}{<div class="top-heading" id="heading-wide"><a href="../">A3 documentation</a> / Go API reference</div>}g;
    s{<div class="top-heading" id="heading-narrow"><a href="index\.html">GoDoc</a></div>}{<div class="top-heading" id="heading-narrow"><a href="../">A3 docs</a></div>}g;
    s{href="/src/github\.com/grafana/a3/([^"?]+)([^"]*)"}{href="https://github.com/grafana/a3/blob/main/$1$2"}g;
    s{href="/pkg/([^"#]+?)/#([^"]+)"}{href="https://pkg.go.dev/$1#$2"}g;
    s{href="/pkg/([^"#]+?)/"}{href="https://pkg.go.dev/$1"}g;
    s{var goVersion = "[^"]*";}{var goVersion = "";}g;
    s{Build version [^<]+\.<br>}{Build version Go.<br>}g;
  '
}

mkdir -p "${generated_dir}/assets"
render_url /lib/godoc/style.css >"${generated_dir}/assets/style.css"
render_url /lib/godoc/jquery.js >"${generated_dir}/assets/jquery.js"
render_url /lib/godoc/godocs.js >"${generated_dir}/assets/godocs.js"

render_url /pkg/github.com/grafana/a3/ | rewrite_html >"${generated_dir}/index.html"

for package in "${packages[@]}"; do
	relative="${package#github.com/grafana/a3/}"
	relative="${relative#pkg/}"
	slug="${relative//\//-}"
  render_url "/pkg/${package}/" | rewrite_html >"${generated_dir}/${slug}.html"
done

# The Agent Observability adapter is a nested optional module so its heavy SDK
# dependencies do not enter A3's root module. It still belongs in the published
# API reference.
agento11y_package="github.com/grafana/a3/instrumentation/agento11y"
render_url "/pkg/${agento11y_package}/" | rewrite_html >"${generated_dir}/instrumentation-agento11y.html"
find "${generated_dir}" -maxdepth 1 -type f -name '*.html' -exec \
  perl -pi \
    -e 's|href="instrumentation/agento11y/"|href="instrumentation-agento11y.html"|g; s|href="https://pkg.go.dev/github.com/grafana/a3/instrumentation/agento11y"|href="instrumentation-agento11y.html"|g' {} +

for package in "${packages[@]}"; do
	relative="${package#github.com/grafana/a3/}"
	relative="${relative#pkg/}"
	slug="${relative//\//-}"
	find "${generated_dir}" -maxdepth 1 -type f -name '*.html' -exec \
		perl -pi \
			-e "s|href=\"pkg/${relative}/\"|href=\"${slug}.html\"|g; s|href=\"${relative}/\"|href=\"${slug}.html\"|g; s|href=\"https://pkg.go.dev/${package}\"|href=\"${slug}.html\"|g; s|href=\"https://pkg.go.dev/${package}#|href=\"${slug}.html#|g" {} +
done

# godoc renders direct child packages with parent-relative links. Rewrite them
# on the parent page after the global package links, including basename
# collisions such as pkg/codex and providers/codex.
for package in "${packages[@]}"; do
	relative="${package#github.com/grafana/a3/}"
	relative="${relative#pkg/}"
	if [[ "${relative}" != */* ]]; then
		continue
	fi
	parent="${relative%/*}"
	child="${relative##*/}"
	parent_slug="${parent//\//-}"
	slug="${relative//\//-}"
	parent_page="${generated_dir}/${parent_slug}.html"
	if [[ -f "${parent_page}" ]]; then
		perl -pi -e "s|href=\"${child}/\"|href=\"${slug}.html\"|g; s|href=\"${child}.html\"|href=\"${slug}.html\"|g" "${parent_page}"
	fi
done
find "${generated_dir}" -maxdepth 1 -type f -name '*.html' -exec \
  perl -pi \
    -e 's|href="https://pkg.go.dev/github.com/grafana/a3#|href="index.html#|g; s|href="https://pkg.go.dev/github.com/grafana/a3"|href="index.html"|g; s{href="((?:cmd|codex|exp|pkg)/[^"]*/)"}{href="https://github.com/grafana/a3/tree/main/$1"}g; s{href="(cmd|codex|exp|pkg)/"}{href="https://github.com/grafana/a3/tree/main/$1/"}g' {} +
find "${generated_dir}" -maxdepth 1 -type f -name '*.html' -exec \
  perl -pi -e 's|href="/LICENSE"|href="https://github.com/grafana/a3/blob/main/LICENSE"|g' {} +

if [[ "${1:-}" == "--check" ]]; then
  if ! diff -ru "${output_dir}" "${generated_dir}"; then
    printf '%s\n' 'generated Go API docs are stale; run: mise run go-docs' >&2
    exit 1
  fi
  exit 0
fi

if [[ $# -ne 0 ]]; then
  printf 'usage: %s [--check]\n' "$0" >&2
  exit 2
fi

rm -rf "${output_dir}"
cp -R "${generated_dir}" "${output_dir}"
