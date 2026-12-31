{
  pkgs,
  microvm,
  homeModule,
}:
{
  home-module = pkgs.callPackage ./home-module.nix {
    inherit microvm;
    module = import ../home.nix;
    injectMicrovm = true;
    name = "bsb-home-module-smoke";
  };
  home-module-wrapper = pkgs.callPackage ./home-module.nix {
    inherit microvm;
    module = homeModule;
    injectMicrovm = false;
    name = "bsb-home-module-wrapper-smoke";
  };
  specsdir-build = pkgs.callPackage ./specsdir-build.nix { };
}
