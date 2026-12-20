# Builds the HM code path: the package with an injected specsDir (linkFarm
# symlinks, box name != example) - guards the go:embed build against
# symlink-only specs dirs.
{ pkgs }:
pkgs.callPackage ../package.nix {
  specsDir = pkgs.linkFarm "bsb-specs-test" [
    {
      name = "test.json";
      path = pkgs.writeText "test-spec.json" (
        builtins.toJSON {
          appName = "test";
          image = "localhost/test:latest";
        }
      );
    }
  ];
}
