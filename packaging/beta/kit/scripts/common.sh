# Shared by the kit's scripts: find the kit directory, following symlinks.
script_path=${BASH_SOURCE[1]}
while [[ -L "$script_path" ]]; do
  script_dir=$(cd -P "$(dirname "$script_path")" && pwd)
  script_path=$(readlink "$script_path")
  [[ "$script_path" = /* ]] || script_path="$script_dir/$script_path"
done
kit=$(cd "$(dirname "$script_path")/.." && pwd)
