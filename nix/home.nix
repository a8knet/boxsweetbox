# Declarative home-manager frontend for bsb: bsb.boxes.<name> defines one
# sandbox box. The module renders each enabled box's spec into a specs dir,
# builds a single bsb binary with all of them embedded, and installs it.
{
  config,
  lib,
  pkgs,
  ...
}:
let
  # nix state dirs of the user, always bind-mounted read-write
  sharedBinds = homeDirectory: [
    "${homeDirectory}/.cache/nix"
    "${homeDirectory}/.local/share/nix"
    "${homeDirectory}/.local/state/nix"
  ];

  programBinds = {
    fish = homeDirectory: [
      "${homeDirectory}/.config/fish"
      "${homeDirectory}/.local/share/fish"
      "${homeDirectory}/.cache/fish"
    ];
    bash = homeDirectory: [
      "${homeDirectory}/.bashrc"
      "${homeDirectory}/.bash_profile"
      "${homeDirectory}/.config/bash"
      "${homeDirectory}/.local/share/bash"
    ];
    mc = homeDirectory: [
      "${homeDirectory}/.config/mc"
      "${homeDirectory}/.local/share/mc"
    ];
    git = homeDirectory: [ "${homeDirectory}/.config/git" ];
    beads = homeDirectory: [ "${homeDirectory}/.config/bd" ];
  };

  shellPackageFor = box: if box.shell == null then config.bsb.shell else box.shell;

  packagesFor =
    box: lib.unique (config.bsb.defaultPackages ++ box.packages ++ [ (shellPackageFor box) ]);

  # config/state dirs bind-mounted read-write when the program is in the
  # box's tool set, including the selected shell package. Matching is by the
  # pname of the reference package, not by identity or attr name: pkgs.bash's
  # pname is "bash-interactive" (attr name would never match), and pinned
  # revs from other nixpkgs instances share the pname but not the
  # derivation (identity would never match them).
  implicitBinds =
    homeDirectory: box:
    lib.concatMap (prog: programBinds.${prog} homeDirectory) (
      lib.filter (prog: lib.any (p: (p.pname or "") == pkgs.${prog}.pname) (packagesFor box)) (
        lib.attrNames programBinds
      )
    );

  mountType = lib.types.submodule (
    { config, ... }:
    {
      options = {
        src = lib.mkOption {
          type = lib.types.str;
          description = "Host source path.";
        };
        dst = lib.mkOption {
          type = lib.types.str;
          default = config.src;
          description = "Container destination path; defaults to src.";
        };
        mode = lib.mkOption {
          type = lib.types.enum [
            "ro"
            "rw"
          ];
          default = "ro";
          description = "Mount mode.";
        };
        required = lib.mkOption {
          type = lib.types.bool;
          default = false;
          description = "Always request this mount; required RW sources may be created when permitted.";
        };
      };
    }
  );

  normalizeMount =
    mount:
    if builtins.isString mount then
      {
        src = mount;
        dst = mount;
        mode = "ro";
        required = false;
      }
    else
      mount;

  renderMount = mount: if mount.dst == mount.src then mount.src else "${mount.src}:${mount.dst}";

  sharedEnvs = [
    "PATH"
    "HOME"
    "USER"
    "LOGNAME"
    "TERM"
    "COLORTERM"
    "LANG"
    "SHELL"
    # resolved from the spec app name, not the host environment
    "BSB_APP"
  ];

  # renders the embedded spec of one box; all box-specific data lives here,
  # the Go code is box-agnostic
  mkSpec =
    name: box:
    let
      # strings because they are only ever interpolated into nss lines
      uid = toString config.bsb.uid;
      gid = toString config.bsb.gid;
      userName = config.home.username;
      homeDirectory = config.home.homeDirectory;

      structuredMounts = map normalizeMount box.mounts;
      mountsFor =
        mode: required:
        map renderMount (
          lib.filter (mount: mount.mode == mode && mount.required == required) structuredMounts
        );

      sandboxTools = pkgs.buildEnv {
        name = "bsb-${name}-tools";
        paths = packagesFor box;
      };

      sandboxImage = pkgs.dockerTools.streamLayeredImage {
        name = "bsb-${name}-container";
        contents = [
          pkgs.dockerTools.binSh
          pkgs.dockerTools.usrBinEnv
          pkgs.coreutils
          pkgs.tzdata
          pkgs.dockerTools.caCertificates
          (pkgs.fakeNss.override {
            extraPasswdLines = [
              "${userName}:x:${uid}:${gid}:${name} container:${homeDirectory}:/bin/sh"
            ];
            extraGroupLines = [ "users:x:${gid}:${userName}" ];
          })
        ];
        fakeRootCommands =
          let
            # fakeRootCommands below runs relative to the image root, not "/"
            homeDir = lib.removePrefix "/" homeDirectory;
          in
          ''
            mkdir -p tmp var/tmp run
            # mountpoints for single-file ro binds, they must exist as files
            touch etc/localtime etc/machine-id
            chmod 1777 tmp var/tmp run
            ln -s ../tmp var/tmp
            ln -s ../run var/run
            # $HOME skeleton owned by the baked user
            mkdir -p \
              "${homeDir}/.cache" \
              "${homeDir}/.config" \
              "${homeDir}/.local/share" \
              "${homeDir}/.local/state"
            chown -R "${uid}:${gid}" "${homeDir}"
          '';
      };
    in
    {
      appName = name;
      image = "localhost/bsb-${name}-container:${sandboxImage.imageTag}";
      imageStream = "${sandboxImage}";
      sleep = "${pkgs.coreutils}/bin/sleep";
      # pid 1 of the sandbox; a bare sleep would leave it without a SIGTERM
      # handler and every stop would run the stop timeout out into SIGKILL
      init = "${pkgs.catatonit}/bin/catatonit";
      sandboxPath = "${sandboxTools}/bin";
      # source path of the pinned nixpkgs (the one this system was built with),
      # used by --package to resolve bare attr names and by --devshell to
      # override nixpkgs inputs of selected project flakes at launch time
      nixpkgsPath = pkgs.path;
      mountsRO = box.roBinds ++ mountsFor "ro" true;
      mountsRW = sharedBinds homeDirectory ++ box.binds ++ mountsFor "rw" true;
      # implicit program binds use try semantics: mounted only when they
      # exist on the host, never created (mountsRW sources would be mkdir'd)
      mountsTry = implicitBinds homeDirectory box ++ box.tryBinds ++ mountsFor "rw" false;
      mountsTryRO = box.tryRoBinds ++ mountsFor "ro" false;
      envPass = sharedEnvs;
      envPrefixes = box.envPrefixes;
      # empty string: the Go side skips a missing env file
      envFile = if box.envFile == null then "" else box.envFile;
      containerFlags = [
        "--userns=keep-id"
        "--group-add"
        "keep-groups"
        "--network"
        "pasta"
        "--cap-drop=ALL"
        "--security-opt"
        "no-new-privileges"
        "--pids-limit=4096"
      ];
      promptSuffix = "[${name}] ";
      shell = lib.getExe (shellPackageFor box);
    };

  boxType = lib.types.submodule (
    { name, config, ... }:
    {
      options = {
        enable = lib.mkEnableOption "sandbox box ${name}" // {
          default = true;
        };
        packages = lib.mkOption {
          type = lib.types.listOf lib.types.package;
          default = [ ];
          description = "Extra nixpkgs packages added to the box's sandbox PATH, e.g. beads.";
        };
        shell = lib.mkOption {
          type = lib.types.nullOr lib.types.package;
          default = null;
          description = "Package providing the interactive shell; null inherits bsb.shell. The package is added to the box tools automatically.";
        };
        envPrefixes = lib.mkOption {
          type = lib.types.listOf lib.types.str;
          default = [ ];
          description = "Environment variable glob patterns passed into the box, e.g. \"BSB_*\".";
        };
        envFile = lib.mkOption {
          type = lib.types.nullOr lib.types.str;
          default = null;
          description = "Env file whose KEY=VALUE entries are passed into the box; unset means none.";
        };
        mounts = lib.mkOption {
          type = lib.types.listOf (lib.types.either lib.types.str mountType);
          default = [ ];
          description = ''
            Structured host mounts. A string is shorthand for a read-only
            mount with identical source and destination and required = false.
            Objects require src and default dst to src, mode to ro, and
            required to false. Required read-write sources may be created.
            Mounts with required = false are mounted only when they exist
            and are never created.
          '';
        };
        binds = lib.mkOption {
          type = lib.types.listOf lib.types.str;
          default = [ ];
          description = "Extra host directories bind-mounted read-write into the box. Config dirs of programs listed in packages are bound automatically.";
        };
        tryBinds = lib.mkOption {
          type = lib.types.listOf lib.types.str;
          default = [ ];
          description = "Host directories bind-mounted read-write only when they exist.";
        };
        tryRoBinds = lib.mkOption {
          type = lib.types.listOf lib.types.str;
          default = [ ];
          description = "Host directories bind-mounted read-only only when they exist, e.g. decrypted secrets.";
        };
        roBinds = lib.mkOption {
          type = lib.types.listOf lib.types.str;
          default = [
            "/etc/machine-id"
            "/etc/localtime"
            "/etc/nix"
            "/etc/static/nix"
          ];
          description = "Files/directories always bind-mounted read-only into the box.";
        };
        spec = lib.mkOption {
          type = lib.types.attrsOf lib.types.anything;
          readOnly = true;
          description = "The rendered spec of this box, embedded into the bsb binary.";
        };
      };
      config.spec = mkSpec name config;
    }
  );

  enabledBoxes = lib.filterAttrs (_: box: box.enable) config.bsb.boxes;

  # one specs dir with <name>.json per enabled box, injected into the package
  # build; null keeps the committed example spec in the standalone flake build
  specsDir =
    if enabledBoxes == { } then
      null
    else
      pkgs.linkFarm "bsb-specs" (
        lib.mapAttrsToList (name: box: {
          name = "${name}.json";
          path = pkgs.writeText "bsb-${name}-spec.json" (builtins.toJSON box.spec);
        }) enabledBoxes
      );

  bsbPackage = pkgs.callPackage ./package.nix { inherit specsDir; };
in
{
  options.bsb = {
    enable = lib.mkOption {
      type = lib.types.bool;
      default = false;
      description = "Install the bsb sandbox launcher.";
    };
    uid = lib.mkOption {
      type = lib.types.int;
      # NixOS auto-assigns 1000 to the first normal user
      default = 1000;
      description = "UID baked into the box image's nss entry.";
    };
    gid = lib.mkOption {
      type = lib.types.int;
      # the `users` group is 100 on NixOS
      default = 100;
      description = "GID baked into the box image's nss entry.";
    };
    shell = lib.mkOption {
      type = lib.types.package;
      default = pkgs.bash;
      description = "Default package providing the interactive shell for all boxes; overridden by bsb.boxes.<name>.shell and added to their tools automatically.";
    };
    defaultPackages = lib.mkOption {
      type = lib.types.listOf lib.types.package;
      default = [ ];
      description = ''
        Packages in every box's sandbox PATH, prepended to PATH inside the
        box (sandboxPath in the spec). The module contributes the core tool
        set as a normal definition: define this option to add more packages
        (lists concatenate), or use lib.mkForce to reset the list.
      '';
    };
    package = lib.mkOption {
      type = lib.types.package;
      readOnly = true;
      description = "The bsb binary with the specs of all enabled boxes embedded.";
    };
    boxes = lib.mkOption {
      type = lib.types.attrsOf boxType;
      default = { };
      description = "Sandbox boxes keyed by box name; each enabled box is embedded into bsb.";
    };
  };

  config = {
    bsb.package = bsbPackage;

    bsb.defaultPackages = with pkgs; [
      bash
      bzip2
      coreutils
      curl
      dash
      diffutils
      file
      findutils
      gawk
      gnugrep
      gnutar
      gzip
      less
      patch
      procps
      ripgrep
      unzip
      which
      xz
      zstd
    ];

    home.packages = lib.mkIf (config.bsb.enable && enabledBoxes != { }) [ config.bsb.package ];

    services.podman.enable = lib.mkIf (config.bsb.enable && enabledBoxes != { }) true;

    warnings = lib.optional (enabledBoxes != { } && !config.bsb.enable) ''
      bsb.boxes are defined but bsb.enable is false: no bsb binary will be
      installed and podman will not be enabled. Set bsb.enable = true to
      install bsb with the configured boxes.
    '';

    # the box name lands in container names and labels and is a positional CLI
    # argument, so keep it podman/flag safe; "all" is reserved for global selectors
    assertions = [
      {
        assertion = lib.all (name: name != "all" && builtins.match "^[a-z0-9][a-z0-9-]*$" name != null) (
          lib.attrNames config.bsb.boxes
        );
        message = "bsb.boxes: box names must match ^[a-z0-9][a-z0-9-]*$ and must not be \"all\", got: ${lib.concatStringsSep ", " (lib.attrNames config.bsb.boxes)}";
      }
    ];
  };
}
