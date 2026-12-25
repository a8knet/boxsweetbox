{
  description = "Box, Sweet Box — bsb: podman sandbox launcher for agent CLIs";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { nixpkgs, ... }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f (import nixpkgs { inherit system; }));
    in
    {
      packages = forAllSystems (pkgs: {
        default = pkgs.callPackage ./nix/package.nix { };
      });

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          env.CGO_ENABLED = "0";

          packages = with pkgs; [
            git
            gitlint
            go
            gopls
            nixfmt
          ];
        };
      });

      checks = forAllSystems (pkgs: import ./nix/checks { inherit pkgs; });

      homeModules.default = import ./nix/home.nix;
    };
}
