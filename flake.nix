{
  description = "p9serve — serve one directory over 9P2000.L, on Linux, macOS and Windows";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-25.11";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils }:
    flake-utils.lib.eachDefaultSystem (system:
      let
        pkgs = import nixpkgs { inherit system; };

        goPackages = pkgs: {
          go = pkgs.go_1_26;
          buildGoModule = pkgs.buildGo126Module;
        };

        p9serve = pkgs.callPackage ./nix/package.nix (goPackages pkgs);
        static = pkgs.pkgsStatic.callPackage ./nix/package.nix (goPackages pkgs.pkgsStatic);
        windows = pkgs.callPackage ./nix/windows.nix {
          callPackage = path: args: pkgs.callPackage path (goPackages pkgs // args);
        };
      in
      {
        packages = {
          default = p9serve;
          inherit p9serve static windows;
        };

        # `nix flake check` builds every variant (the native one runs the tests) and checks formatting.
        checks = {
          inherit p9serve windows;
          gofmt = pkgs.runCommand "gofmt" { nativeBuildInputs = [ pkgs.go_1_26 ]; } ''
            cd ${./.}
            test -z "$(gofmt -l .)" || { gofmt -d .; exit 1; }
            touch $out
          '';
        } // pkgs.lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
          inherit static;
        };

        devShells.default = pkgs.mkShell {
          packages = [ pkgs.go_1_26 pkgs.gopls ];
        };

        apps.default = flake-utils.lib.mkApp { drv = p9serve; };
      });
}
