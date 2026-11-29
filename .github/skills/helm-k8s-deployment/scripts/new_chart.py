#!/usr/bin/env python3
"""Scaffold a Helm chart that follows the kovko.top deployment conventions.

Copies assets/chart into <repo>/helm/<name>, resolves the `#@if <flag>` / `#@else` /
`#@endif` directives (flags: api, postgresql), fills the __PLACEHOLDERS__, creates the
gitignored environment values file and makes sure .gitignore lists it.
"""

import argparse
import pathlib
import re
import shutil
import sys

SKILL_DIR = pathlib.Path(__file__).resolve().parent.parent
SKELETON_DIR = SKILL_DIR / "assets" / "chart"
ENV_VALUES_TEMPLATE = SKILL_DIR / "assets" / "kovkotop-values.yaml"
CHART_NAME_PATTERN = re.compile(r"^[a-z0-9]([-a-z0-9]*[a-z0-9])?$")
DIRECTIVE_PREFIX = "#@"


def resolve_directives(text, flags, source):
    output_lines = []
    condition_stack = []
    for line_number, line in enumerate(text.splitlines(keepends=True), start=1):
        stripped = line.strip()
        if not stripped.startswith(DIRECTIVE_PREFIX):
            if all(condition_stack):
                output_lines.append(line)
            continue

        keyword, _, argument = stripped[len(DIRECTIVE_PREFIX):].partition(" ")
        argument = argument.strip()
        if keyword == "if":
            flag_name = argument.lstrip("!")
            if flag_name not in flags:
                sys.exit(f"{source}:{line_number}: unknown flag '{flag_name}'")
            condition_stack.append(flags[flag_name] != argument.startswith("!"))
        elif keyword == "else" and condition_stack:
            condition_stack[-1] = not condition_stack[-1]
        elif keyword == "endif" and condition_stack:
            condition_stack.pop()
        else:
            sys.exit(f"{source}:{line_number}: invalid directive '{stripped}'")

    if condition_stack:
        sys.exit(f"{source}: unterminated #@if")
    return "".join(output_lines)


def render(text, flags, replacements, source):
    text = resolve_directives(text, flags, source)
    for placeholder, value in replacements.items():
        text = text.replace(placeholder, value)
    leftover = re.findall(r"__[A-Z_]+__", text)
    if leftover:
        sys.exit(f"{source}: unresolved placeholders {sorted(set(leftover))}")
    return text


def ensure_gitignored(repository_dir, file_name):
    gitignore_path = repository_dir / ".gitignore"
    existing_lines = gitignore_path.read_text().splitlines() if gitignore_path.exists() else []
    if file_name in (line.strip() for line in existing_lines):
        return False
    with gitignore_path.open("a") as gitignore:
        if existing_lines and existing_lines[-1].strip():
            gitignore.write("\n")
        gitignore.write(f"# Environment values with secrets\n{file_name}\n")
    return True


def parse_arguments():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--repo", required=True, type=pathlib.Path, help="application repository root")
    parser.add_argument("--name", required=True, help="chart name (DNS label, e.g. my-app)")
    parser.add_argument("--type", required=True, choices=["web", "api"],
                        help="web = user-facing app or frontend (gets a WebEndpoint); api = backend API (no WebEndpoint)")
    parser.add_argument("--postgres", action="store_true", help="bundle a PostgreSQL StatefulSet")
    parser.add_argument("--port", type=int, default=8080, help="container port (default 8080)")
    parser.add_argument("--health-path", default="/", help="HTTP path for liveness/readiness probes (default /)")
    parser.add_argument("--image", help="image repository (default hocikto19/<name>)")
    parser.add_argument("--host", help="production hostname (default <name>.kovko.top)")
    parser.add_argument("--path-prefix", default="/api", help="route prefix for --type api (default /api)")
    parser.add_argument("--display-name", default="", help="WebEndpoint tile name (required for --type web)")
    parser.add_argument("--description", default="", help="WebEndpoint and chart description (required for --type web)")
    parser.add_argument("--chart-dir", default="helm", help="directory under the repo that holds charts (default helm)")
    parser.add_argument("--env-file", default="kovkotop-values.yaml", help="environment values file name")
    arguments = parser.parse_args()
    if arguments.type == "web" and not (arguments.display_name.strip() and arguments.description.strip()):
        parser.error("--type web needs --display-name and --description for its WebEndpoint")
    arguments.display_name = arguments.display_name.strip()
    arguments.description = arguments.description.strip()
    return arguments


def main():
    arguments = parse_arguments()
    if not CHART_NAME_PATTERN.match(arguments.name):
        sys.exit(f"invalid chart name '{arguments.name}': use lowercase letters, digits and '-'")
    if arguments.type == "api" and not arguments.path_prefix.startswith("/"):
        sys.exit("--path-prefix must start with '/'")

    repository_dir = arguments.repo.resolve()
    if not repository_dir.is_dir():
        sys.exit(f"repository directory {repository_dir} does not exist")
    chart_dir = repository_dir / arguments.chart_dir / arguments.name
    if chart_dir.exists():
        sys.exit(f"{chart_dir} already exists; update it by hand following SKILL.md")

    flags = {"api": arguments.type == "api", "postgresql": arguments.postgres}
    replacements = {
        "__CHART_DESCRIPTION__": arguments.description or f"Helm chart for {arguments.name}",
        "__CHART_SNAKE__": arguments.name.replace("-", "_"),
        "__CHART__": arguments.name,
        "__IMAGE__": arguments.image or f"hocikto19/{arguments.name}",
        "__PORT__": str(arguments.port),
        "__HEALTH_PATH__": arguments.health_path,
        "__HOSTNAME__": f"{arguments.name}.example.com",
        "__PROD_HOSTNAME__": arguments.host or f"{arguments.name}.kovko.top",
        "__PATH_PREFIX__": arguments.path_prefix,
        "__DISPLAY_NAME__": arguments.display_name.replace('"', '\\"'),
        "__DESCRIPTION__": arguments.description.replace('"', '\\"'),
    }

    created_files = []
    for source_path in sorted(SKELETON_DIR.rglob("*")):
        if not source_path.is_file():
            continue
        content = render(source_path.read_text(), flags, replacements, source_path)
        if not content.strip():
            continue
        target_path = chart_dir / source_path.relative_to(SKELETON_DIR)
        target_path.parent.mkdir(parents=True, exist_ok=True)
        target_path.write_text(content)
        shutil.copymode(source_path, target_path)
        created_files.append(target_path)

    env_values_path = repository_dir / arguments.env_file
    if env_values_path.exists():
        print(f"kept existing {env_values_path}; merge the keys from {ENV_VALUES_TEMPLATE} by hand")
    else:
        env_values_path.write_text(render(ENV_VALUES_TEMPLATE.read_text(), flags, replacements, ENV_VALUES_TEMPLATE))
        created_files.append(env_values_path)
    if ensure_gitignored(repository_dir, arguments.env_file):
        print(f"added {arguments.env_file} to {repository_dir / '.gitignore'}")

    for created_file in created_files:
        print(f"created {created_file.relative_to(repository_dir)}")


if __name__ == "__main__":
    main()
