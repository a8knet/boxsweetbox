{
  buildGoModule,
  installShellFiles,
  lib,
  specsDir ? null,
}:
let
  pname = "bsb";
  version = "0.1.0";
in
buildGoModule {
  inherit pname version;

  src = ./..;

  vendorHash = "sha256-eooc2ssq8LoAgYUlLu+05xn8SqJIXHpq6M8M6Xk9w5c=";
  env.CGO_ENABLED = "0";

  # --version prints this; dev builds default to "dev"
  ldflags = [ "-X main.version=${version}" ];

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
    # fish and zsh render completion descriptions; bash keeps them off
    "$out/bin/${pname}" completion bash --no-descriptions > bsb.bash
    "$out/bin/${pname}" completion zsh > bsb.zsh
    "$out/bin/${pname}" completion fish > bsb.fish
    installShellCompletion --cmd ${pname} bsb.bash bsb.zsh bsb.fish
  '';

  meta = {
    description = "Podman sandbox launcher for agent CLIs";
    mainProgram = pname;
    license = lib.licenses.mit;
  };
}
