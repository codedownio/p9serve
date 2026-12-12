{ lib
, buildGoModule
, go
, nukeReferences
}:

buildGoModule {
  pname = "p9serve";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      (lib.fileset.fileFilter (file: file.hasExt "go") ../.)
    ];
  };

  # Module cache rather than a vendor tree: the hash then follows go.sum alone.
  proxyVendor = true;
  vendorHash = "sha256-CBr0qkW8H5VZkvH6U8/CsCkIWsNP7H0Dchqgwc7iJYM=";

  env.CGO_ENABLED = 0;

  ldflags = [ "-s" "-w" ];

  nativeBuildInputs = [ nukeReferences ];

  # The license texts of everything linked into the binary.
  postBuild = ''
    licenses=$out/share/licenses/p9serve/THIRD_PARTY_LICENSES
    mkdir -p "$(dirname "$licenses")"
    {
      echo "p9serve includes the following third-party software."
      printf '\n%s\n\n' "==== Go standard library and runtime ===="
      tar -xOf ${go.src} go/LICENSE
      go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' . | sort -u | while read -r path version dir; do
        printf '\n%s\n\n' "==== $path $version ===="
        cat "$dir"/LICENSE*
        if [ -e "$dir/NOTICE" ]; then cat "$dir/NOTICE"; fi
      done
    } > "$licenses"
  '';

  # The Go runtime embeds tzdata and iana-etc paths as lookup fallbacks.
  postFixup = ''
    nuke-refs $out/bin/p9serve
  '';

  allowedReferences = [];

  meta = {
    description = "Serves one directory over 9P2000.L";
    homepage = "https://github.com/codedownio/p9serve";
    license = lib.licenses.asl20;
    mainProgram = "p9serve";
    platforms = lib.platforms.unix;
  };
}
