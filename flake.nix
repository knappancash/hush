{
  description = "Hush: a desktop viewer for sops-encrypted secrets";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      forAllSystems = nixpkgs.lib.genAttrs [
        "x86_64-linux"
        "aarch64-linux"
      ];
    in
    {
      packages = forAllSystems (system: rec {
        hush = nixpkgs.legacyPackages.${system}.callPackage ./package.nix { };
        default = hush;
      });

      overlays.default = final: prev: { hush = final.callPackage ./package.nix { }; };
    };
}
