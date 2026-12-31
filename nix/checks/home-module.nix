# Smoke-evaluates nix/home.nix without home-manager: stubs the HM options the
# module touches, then checks enable/boxes/podman/assertion behavior. Fails
# evaluation if any expectation mismatches.
{
  pkgs,
  microvm,
  module,
  injectMicrovm,
  name,
}:
let
  lib = pkgs.lib;
  stubs = {
    options = {
      home.packages = lib.mkOption {
        type = lib.types.listOf lib.types.package;
        default = [ ];
      };
      home.username = lib.mkOption {
        type = lib.types.str;
        default = "user";
      };
      home.homeDirectory = lib.mkOption {
        type = lib.types.str;
        default = "/home/user";
      };
      services.podman.enable = lib.mkOption {
        type = lib.types.bool;
        default = false;
      };
      # declared by the NixOS/HM base modules in a real system
      assertions = lib.mkOption {
        type = lib.types.listOf (
          lib.types.submodule {
            options = {
              assertion = lib.mkOption { type = lib.types.bool; };
              message = lib.mkOption { type = lib.types.str; };
            };
          }
        );
        default = [ ];
      };
      warnings = lib.mkOption {
        type = lib.types.listOf lib.types.str;
        default = [ ];
      };
    };
  };
  evalWith =
    extra:
    lib.evalModules {
      modules = [
        module
        stubs
        extra
      ];
      specialArgs = {
        inherit pkgs;
      }
      // lib.optionalAttrs injectMicrovm { inherit microvm; };
    };
  ok = evalWith {
    bsb.enable = true;
    bsb.boxes.test-box = {
      packages = [
        pkgs.hello
      ];
      shell = pkgs.fish;
      envPrefixes = [ "BSB_*" ];
      envFile = "/run/secrets/box-env";
    };
    bsb.boxes.plain-box = { };
  };
  disabled = evalWith { };
  enabledNoBoxes = evalWith { bsb.enable = true; };
  boxesButDisabled = evalWith { bsb.boxes.test-box = { }; };
  badAssertions =
    lib.all (a: a.assertion)
      (evalWith { bsb.boxes."Bad_Name" = { }; }).config.assertions;
  allBoxAssertions = lib.all (a: a.assertion) (evalWith { bsb.boxes.all = { }; }).config.assertions;
  commandNameAssertions =
    lib.all (a: a.assertion)
      (evalWith {
        bsb.boxes.boxes = { };
        bsb.boxes.up = { };
        bsb.boxes.help = { };
      }).config.assertions;
  spec = ok.config.bsb.boxes.test-box.spec;
  plainSpec = ok.config.bsb.boxes.plain-box.spec;
  mountDefaults = {
    bsb.defaultBinds = [ "/tmp/default-rw" ];
    bsb.defaultTryBinds = [ "/tmp/default-try-rw" ];
    bsb.defaultRoBinds = [ "/tmp/default-ro" ];
    bsb.defaultTryRoBinds = [ "/tmp/default-try-ro" ];
  };
  microvmEval = evalWith (
    lib.recursiveUpdate mountDefaults {
      bsb.enable = true;
      bsb.boxes.microvm-box = {
        backend = "microvm";
      };
    }
  );
  microvmBox = microvmEval.config.bsb.boxes.microvm-box;
  microvmMountedEval = evalWith (
    lib.recursiveUpdate mountDefaults {
      bsb.enable = true;
      bsb.boxes.microvm-box = {
        backend = "microvm";
        binds = [ "/tmp/explicit-rw" ];
        roBinds = lib.mkForce [ "/tmp/explicit-ro" ];
        tryBinds = [ "/tmp/explicit-try-rw" ];
        tryRoBinds = [ "/tmp/explicit-try-ro" ];
      };
    }
  );
  microvmMountedBox = microvmMountedEval.config.bsb.boxes.microvm-box;
  globalShellBoxes =
    (evalWith {
      bsb.shell = pkgs.zsh;
      bsb.boxes.inherit-shell = { };
      bsb.boxes.override-shell = {
        shell = pkgs.fish;
      };
    }).config.bsb.boxes;
  hasFishBind = lib.any (b: lib.hasSuffix "/.config/fish" b);
  hasBashBind = lib.any (b: lib.hasSuffix "/.bashrc" b);
  customUid = (evalWith { bsb.uid = 1001; }).config.bsb.uid;
  addedPkgs = (evalWith { bsb.defaultPackages = [ pkgs.hello ]; }).config.bsb.defaultPackages;
  resetPkgs =
    (evalWith { bsb.defaultPackages = lib.mkForce [ pkgs.hello ]; }).config.bsb.defaultPackages;
  pn = ps: map (p: p.pname or "") ps;
  explicitBoxes =
    (evalWith {
      bsb.defaultBinds = [ "/tmp/default-rw" ];
      bsb.defaultTryBinds = [ "/tmp/default-try-rw" ];
      bsb.defaultRoBinds = [ "/tmp/default-ro" ];
      bsb.defaultTryRoBinds = [ "/tmp/default-try-ro" ];
      bsb.boxes.explicit-box = {
        packages = [ pkgs.fish ];
        binds = [ "/tmp/rw" ];
        tryBinds = [ "/tmp/try-rw" ];
        tryRoBinds = [ "/tmp/try-ro" ];
        roBinds = lib.mkForce [ "/tmp/ro" ];
      };
      bsb.boxes.defaults-only = {
        roBinds = lib.mkForce [ ];
      };
    }).config.bsb.boxes;
  explicitSpec = explicitBoxes.explicit-box.spec;
  defaultsOnlySpec = explicitBoxes.defaults-only.spec;
  results = {
    packageIsDerivation = ok.config.bsb.package ? outPath;
    podmanImplied = ok.config.services.podman.enable;
    installedWhenEnabled = builtins.length ok.config.home.packages == 1;
    notInstalledWhenDisabled = builtins.length disabled.config.home.packages == 0;
    notInstalledWhenBoxesButDisabled = builtins.length boxesButDisabled.config.home.packages == 0;
    podmanNotImpliedWhenDisabled = !boxesButDisabled.config.services.podman.enable;
    warnsWhenBoxesButDisabled = builtins.length boxesButDisabled.config.warnings > 0;
    noWarningWhenNoBoxes = builtins.length disabled.config.warnings == 0;
    notInstalledWhenEnabledNoBoxes = builtins.length enabledNoBoxes.config.home.packages == 0;
    podmanNotImpliedWhenEnabledNoBoxes = !enabledNoBoxes.config.services.podman.enable;
    silentWhenEnabledNoBoxes = builtins.length enabledNoBoxes.config.warnings == 0;
    badBoxNameRejected = !badAssertions;
    allBoxRejected = !allBoxAssertions;
    commandNamesAccepted = commandNameAssertions;
    specAppName = spec.appName;
    specPrompt = spec.promptSuffix;
    specShell = spec.shell;
    plainSpecShell = plainSpec.shell;
    globalShellInherited = globalShellBoxes.inherit-shell.spec.shell;
    globalShellOverridden = globalShellBoxes.override-shell.spec.shell;
    specHasNoLabel = !(spec ? label);
    microvmBackend = microvmBox.spec.backend;
    microvmRunnerPresent = microvmBox.spec.microvm.runner != "";
    microvmGcRootPresent = microvmBox.microvmGcRoot != null;
    microvmMountsEmpty =
      microvmBox.spec.mountsRO == [ ]
      && microvmBox.spec.mountsRW == [ ]
      && microvmBox.spec.mountsTry == [ ]
      && microvmBox.spec.mountsTryRO == [ ];
    microvmExplicitMountsRendered =
      microvmMountedBox.spec.mountsRO == [ "/tmp/explicit-ro" ]
      && microvmMountedBox.spec.mountsRW == [ "/tmp/explicit-rw" ]
      && microvmMountedBox.spec.mountsTry == [ "/tmp/explicit-try-rw" ]
      && microvmMountedBox.spec.mountsTryRO == [ "/tmp/explicit-try-ro" ];
    microvmAssertionsPass =
      lib.all (a: a.assertion) microvmEval.config.assertions
      && lib.all (a: a.assertion) microvmMountedEval.config.assertions;
    microvmWorkspaceRemoved = !(microvmBox.spec.microvm ? workspace);
    microvmPodmanDisabled = !microvmEval.config.services.podman.enable;
    microvmHomePackages = builtins.length microvmEval.config.home.packages == 2;
    specEnvPrefixes = spec.envPrefixes;
    specEnvFile = spec.envFile;
    plainEnvFileEmpty = plainSpec.envFile == "";
    noImplicitFishBind = !hasFishBind spec.mountsTry;
    noImplicitBashBinds = !hasBashBind plainSpec.mountsTry;
    explicitMountsRO = explicitSpec.mountsRO;
    explicitMountsRW = explicitSpec.mountsRW;
    explicitMountsTry = explicitSpec.mountsTry;
    explicitMountsTryRO = explicitSpec.mountsTryRO;
    defaultsOnlyMountsRO = defaultsOnlySpec.mountsRO;
    defaultsOnlyMountsRW = defaultsOnlySpec.mountsRW;
    defaultsOnlyMountsTry = defaultsOnlySpec.mountsTry;
    defaultsOnlyMountsTryRO = defaultsOnlySpec.mountsTryRO;
    defaultUid = ok.config.bsb.uid;
    defaultGid = ok.config.bsb.gid;
    uidOverride = customUid;
    defaultHasCoreutils = lib.elem "coreutils" (pn ok.config.bsb.defaultPackages);
    addKeepsDefaults = lib.elem "coreutils" (pn addedPkgs) && lib.elem "hello" (pn addedPkgs);
    resetDropsDefaults = pn resetPkgs == [ "hello" ];
  };
  expected = {
    packageIsDerivation = true;
    podmanImplied = true;
    installedWhenEnabled = true;
    notInstalledWhenDisabled = true;
    notInstalledWhenBoxesButDisabled = true;
    podmanNotImpliedWhenDisabled = true;
    warnsWhenBoxesButDisabled = true;
    noWarningWhenNoBoxes = true;
    notInstalledWhenEnabledNoBoxes = true;
    podmanNotImpliedWhenEnabledNoBoxes = true;
    silentWhenEnabledNoBoxes = true;
    badBoxNameRejected = true;
    allBoxRejected = true;
    commandNamesAccepted = true;
    specAppName = "test-box";
    specPrompt = "[test-box] ";
    specShell = lib.getExe pkgs.fish;
    plainSpecShell = lib.getExe pkgs.bash;
    globalShellInherited = lib.getExe pkgs.zsh;
    globalShellOverridden = lib.getExe pkgs.fish;
    specHasNoLabel = true;
    microvmBackend = "microvm";
    microvmRunnerPresent = true;
    microvmGcRootPresent = true;
    microvmMountsEmpty = true;
    microvmExplicitMountsRendered = true;
    microvmAssertionsPass = true;
    microvmWorkspaceRemoved = true;
    microvmPodmanDisabled = true;
    microvmHomePackages = true;
    specEnvPrefixes = [ "BSB_*" ];
    specEnvFile = "/run/secrets/box-env";
    plainEnvFileEmpty = true;
    noImplicitFishBind = true;
    noImplicitBashBinds = true;
    explicitMountsRO = [
      "/tmp/default-ro"
      "/tmp/ro"
    ];
    explicitMountsRW = [
      "/home/user/.cache/nix"
      "/home/user/.local/share/nix"
      "/home/user/.local/state/nix"
      "/tmp/default-rw"
      "/tmp/rw"
    ];
    explicitMountsTry = [
      "/tmp/default-try-rw"
      "/tmp/try-rw"
    ];
    explicitMountsTryRO = [
      "/tmp/default-try-ro"
      "/tmp/try-ro"
    ];
    defaultsOnlyMountsRO = [ "/tmp/default-ro" ];
    defaultsOnlyMountsRW = [
      "/home/user/.cache/nix"
      "/home/user/.local/share/nix"
      "/home/user/.local/state/nix"
      "/tmp/default-rw"
    ];
    defaultsOnlyMountsTry = [ "/tmp/default-try-rw" ];
    defaultsOnlyMountsTryRO = [ "/tmp/default-try-ro" ];
    defaultUid = 1000;
    defaultGid = 100;
    uidOverride = 1001;
    defaultHasCoreutils = true;
    addKeepsDefaults = true;
    resetDropsDefaults = true;
  };
  mismatches = lib.filterAttrs (k: _: results.${k} != expected.${k}) expected;
  # Inspect generated account, SSH, and mount artifacts as well as executables.
  microvmCheck = ''
    test -x '${microvmBox.spec.microvm.runner}'
    test -x '${microvmBox.spec.microvm.ssh}'
    test -x '${microvmBox.spec.microvm.virtiofsd}'
    runner='${microvmBox.spec.microvm.runner}'
    system_init=$(grep -o 'init=/nix/store/[^ ]*/init' "$runner" | head -n 1 | cut -d= -f2)
    system_dir=$(dirname "$system_init")
    users_json=$(grep -o '/nix/store/[^ ]*-users-groups.json' "$system_dir/activate" | head -n 1)
    grep -q '"hashedPassword":[[:space:]]*"\*"' "$users_json"
    grep -q '^PasswordAuthentication no$' "$system_dir/etc/ssh/sshd_config"
    grep -q '^KbdInteractiveAuthentication no$' "$system_dir/etc/ssh/sshd_config"
    grep -q '^UsePAM no$' "$system_dir/etc/ssh/sshd_config"
    mount_unit="$system_dir/etc/systemd/system/bsb-mounts.service"
    test -f "$mount_unit"
    grep -q '^ImportCredential=bsb_mounts$' "$mount_unit"
    grep -q '^Before=sshd.service$' "$mount_unit"
    grep -q 'bsb-mounts.service' "$system_dir/etc/systemd/system/sshd.service"
    mount_script=$(grep -o '/nix/store/[^ ]*-unit-script-bsb-mounts-start/bin/bsb-mounts-start' "$mount_unit" | head -n 1)
    grep -q 'mount -t virtiofs -o "$mode,nosuid,nodev" "$tag" "$target"' "$mount_script"
    grep -q 'missing mount credential' "$mount_script"
    grep -q 'failed to mount' "$mount_script"
    grep -q 'if \[ ! -d "\$target" \]' "$mount_script"
    grep -q 'done < "$CREDENTIALS_DIRECTORY/bsb_mounts"' "$mount_script"
    if grep -q '/workspace' "$system_dir/etc/fstab"; then
      echo 'fixed workspace remains in guest fstab' >&2
      exit 1
    fi
  '';
in
if mismatches == { } then
  pkgs.runCommand name { } ''
    test -x '${spec.sandboxPath}/fish'
    test -x '${plainSpec.sandboxPath}/bash'
    test -x '${globalShellBoxes.inherit-shell.spec.sandboxPath}/zsh'
    test -x '${globalShellBoxes.override-shell.spec.sandboxPath}/fish'
    ${microvmCheck}
    echo '${builtins.toJSON results}' > "$out"
  ''
else
  throw "bsb home module smoke mismatches: ${builtins.toJSON mismatches}"
