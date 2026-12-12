# The Windows build, cross-compiled: callPackage this with the same arguments as package.nix.
{ callPackage }:

(callPackage ./package.nix {}).overrideAttrs (old: {
  env = (old.env or {}) // { GOOS = "windows"; GOARCH = "amd64"; };
  # The tests are host binaries for the target, and strip and patchelf corrupt a PE binary.
  doCheck = false;
  dontFixup = true;
  postInstall = ''
    mv $out/bin/windows_amd64/p9serve.exe $out/bin/
    rmdir $out/bin/windows_amd64
    nuke-refs $out/bin/p9serve.exe
  '';
})
