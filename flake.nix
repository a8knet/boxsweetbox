{
  description = "Box, Sweet Box — bsb: podman sandbox launcher for agent CLIs";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    microvm.url = "github:microvm-nix/microvm.nix";
    microvm.inputs.nixpkgs.follows = "nixpkgs";
  };

  outputs =
    { nixpkgs, microvm, ... }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f (import nixpkgs { inherit system; }));
      homeModule = { ... }: {
        _module.args = { inherit microvm; };
        imports = [ ./nix/home.nix ];
      };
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

      checks = forAllSystems (pkgs: import ./nix/checks { inherit pkgs microvm homeModule; });

      homeModules.default = homeModule;
    };
}
