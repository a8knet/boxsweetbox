{ pkgs }:
{
  home-module = pkgs.callPackage ./home-module.nix { };
}
