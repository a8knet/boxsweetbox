{
  buildGoModule,
  installShellFiles,
  lib,
  specsDir ? null,
}:
let
  pname = "bsb";
in
buildGoModule {
  inherit pname;
  version = "0.1.0";

  src = ./..;

  vendorHash = "sha256-7K17JaXFsjf163g5PXCb5ng2gYdotnZ2IDKk8KFjNj0=";
  env.CGO_ENABLED = "0";

  subPackages = [ "cmd/bsb" ];

  # the HM module passes the specs directory it generated, the flake build
  # uses the committed example so go:embed always has files to embed
  preBuild = lib.optionalString (specsDir != null) ''
    rm -rf internal/spec/specs
    # -L dereferences: linkFarm specsDir is symlinks, go:embed skips them
    cp -rL ${specsDir} internal/spec/specs
  '';

  doCheck = true;

  nativeBuildInputs = [ installShellFiles ];

  postInstall = ''
    "$out/bin/${pname}" completion bash --no-descriptions > bsb.bash
    "$out/bin/${pname}" completion zsh --no-descriptions > bsb.zsh
    "$out/bin/${pname}" completion fish --no-descriptions > bsb.fish
    installShellCompletion --cmd ${pname} bsb.bash bsb.zsh bsb.fish
  '';

  meta = {
    description = "Podman sandbox launcher for agent CLIs";
    mainProgram = pname;
    license = lib.licenses.mit;
  };
}
