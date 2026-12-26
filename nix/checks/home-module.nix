# Smoke-evaluates nix/home.nix without home-manager: stubs the HM options the
# module touches, then checks enable/boxes/podman/assertion behavior. Fails
# evaluation if any expectation mismatches.
{ pkgs }:
let
  lib = pkgs.lib;
  module = import ../home.nix;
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
      specialArgs = { inherit pkgs; };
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
  # simulates a pinned rev from another nixpkgs instance: same pname,
  # different derivation (exact-identity matching would miss it)
  foreignBeads = pkgs.beads.overrideAttrs (old: {
    version = "0.0-foreign";
    # version bump is only a lever for a different derivation; the source
    # is intentionally untouched
    __intentionallyOverridingVersion = true;
  });
  foreignSpec =
    (evalWith {
      bsb.boxes.foreign-box = {
        packages = [ foreignBeads ];
      };
    }).config.bsb.boxes.foreign-box.spec;
  hasBeadBind = lib.any (b: lib.hasSuffix "/.config/bd" b);
  structuredSpec =
    (evalWith {
      bsb.defaultPackages = lib.mkForce [ ];
      bsb.boxes.structured = {
        shell = pkgs.hello;
        roBinds = lib.mkForce [ "/tmp/legacy-ro" ];
        binds = [ "/tmp/legacy-rw" ];
        tryBinds = [ "/tmp/legacy-try-rw" ];
        tryRoBinds = [ "/tmp/legacy-try-ro" ];
        mounts = [
          "/tmp/string-default"
          {
            src = "/tmp/attr-default";
          }
          {
            src = "/tmp/rw";
            mode = "rw";
            required = true;
          }
          {
            src = "/tmp/ro";
            required = true;
          }
          {
            src = "/tmp/try-rw";
            dst = "/tmp/dst-rw";
            mode = "rw";
          }
          {
            src = "/tmp/try-ro";
            dst = "/tmp/dst-ro";
          }
          {
            src = "/tmp/rw-second";
            mode = "rw";
            required = true;
          }
        ];
      };
    }).config.bsb.boxes.structured.spec;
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
    specEnvPrefixes = spec.envPrefixes;
    specEnvFile = spec.envFile;
    plainEnvFileEmpty = plainSpec.envFile == "";
    fishBindImplicit = hasFishBind spec.mountsTry;
    noFishBindWhenAbsent = !hasFishBind plainSpec.mountsTry;
    bashBindsDefaultOn = hasBashBind plainSpec.mountsTry;
    implicitNotInRW = !hasFishBind spec.mountsRW && !hasBashBind plainSpec.mountsRW;
    foreignPnameMatch = hasBeadBind foreignSpec.mountsTry;
    foreignNotIdentity = foreignBeads != pkgs.beads;
    structuredMountsRO = structuredSpec.mountsRO;
    structuredMountsRW = structuredSpec.mountsRW;
    structuredMountsTry = structuredSpec.mountsTry;
    structuredMountsTryRO = structuredSpec.mountsTryRO;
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
    specEnvPrefixes = [ "BSB_*" ];
    specEnvFile = "/run/secrets/box-env";
    plainEnvFileEmpty = true;
    fishBindImplicit = true;
    noFishBindWhenAbsent = true;
    bashBindsDefaultOn = true;
    implicitNotInRW = true;
    foreignPnameMatch = true;
    foreignNotIdentity = true;
    structuredMountsRO = [
      "/tmp/legacy-ro"
      "/tmp/ro"
    ];
    structuredMountsRW = [
      "/home/user/.cache/nix"
      "/home/user/.local/share/nix"
      "/home/user/.local/state/nix"
      "/tmp/legacy-rw"
      "/tmp/rw"
      "/tmp/rw-second"
    ];
    structuredMountsTry = [
      "/tmp/legacy-try-rw"
      "/tmp/try-rw:/tmp/dst-rw"
    ];
    structuredMountsTryRO = [
      "/tmp/legacy-try-ro"
      "/tmp/string-default"
      "/tmp/attr-default"
      "/tmp/try-ro:/tmp/dst-ro"
    ];
    defaultUid = 1000;
    defaultGid = 100;
    uidOverride = 1001;
    defaultHasCoreutils = true;
    addKeepsDefaults = true;
    resetDropsDefaults = true;
  };
  mismatches = lib.filterAttrs (k: _: results.${k} != expected.${k}) expected;
in
if mismatches == { } then
  pkgs.runCommand "bsb-home-module-smoke" { } ''
    test -x '${spec.sandboxPath}/fish'
    test -x '${plainSpec.sandboxPath}/bash'
    test -x '${globalShellBoxes.inherit-shell.spec.sandboxPath}/zsh'
    test -x '${globalShellBoxes.override-shell.spec.sandboxPath}/fish'
    echo '${builtins.toJSON results}' > "$out"
  ''
else
  throw "bsb home module smoke mismatches: ${builtins.toJSON mismatches}"
