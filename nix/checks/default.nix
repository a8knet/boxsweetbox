{ pkgs }:
{
  home-module = pkgs.callPackage ./home-module.nix { };
  specsdir-build = pkgs.callPackage ./specsdir-build.nix { };
}
