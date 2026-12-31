# Declarative home-manager frontend for bsb: bsb.boxes.<name> defines one
# sandbox box. The module renders each enabled box's spec into a specs dir,
# builds a single bsb binary with all of them embedded, and installs it.
{
  config,
  lib,
  pkgs,
  microvm,
  ...
}:
let
  # nix state dirs of the user, always bind-mounted read-write
  sharedBinds = homeDirectory: [
    "${homeDirectory}/.cache/nix"
    "${homeDirectory}/.local/share/nix"
    "${homeDirectory}/.local/state/nix"
  ];

  shellPackageFor = box: if box.shell == null then config.bsb.shell else box.shell;

  packagesFor =
    box: lib.unique (config.bsb.defaultPackages ++ box.packages ++ [ (shellPackageFor box) ]);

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
      mountsRO = config.bsb.defaultRoBinds ++ box.roBinds;
      mountsRW = sharedBinds homeDirectory ++ config.bsb.defaultBinds ++ box.binds;
      # try binds are mounted only when they exist, never created
      # (mountsRW sources would be mkdir'd)
      mountsTry = config.bsb.defaultTryBinds ++ box.tryBinds;
      mountsTryRO = config.bsb.defaultTryRoBinds ++ box.tryRoBinds;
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

  # Render the separate microvm path only for boxes that select it. The
  # existing mkSpec above remains the Podman compatibility path.
  mkMicrovm =
    name: box:
    let
      userName = config.home.username;
      sandboxTools = pkgs.buildEnv {
        name = "bsb-${name}-microvm-tools";
        paths = packagesFor box;
      };
      guest = import ./microvm.nix {
        inherit
          microvm
          pkgs
          lib
          name
          userName
          ;
        tools = sandboxTools;
        uid = config.bsb.uid;
        gid = config.bsb.gid;
      };
    in
    {
      gcRoot = guest.gcRoot;
      spec = {
        appName = name;
        backend = "microvm";
        microvm = {
          runner = "${guest.runner}/bin/microvm-run";
          shutdown = "${guest.runner}/bin/microvm-shutdown";
          virtiofsd = "${pkgs.virtiofsd}/bin/virtiofsd";
          virtiofsdSandbox = "namespace";
          ssh = "${pkgs.openssh}/bin/ssh";
          sshKeygen = "${pkgs.openssh}/bin/ssh-keygen";
          user = userName;
          workspace = "/workspace";
        };
        sandboxPath = "${sandboxTools}/bin";
        nixpkgsPath = pkgs.path;
        mountsRO = box.roBinds;
        mountsRW = box.binds;
        mountsTry = box.tryBinds;
        mountsTryRO = box.tryRoBinds;
        envPass = sharedEnvs;
        envPrefixes = box.envPrefixes;
        envFile = if box.envFile == null then "" else box.envFile;
        promptSuffix = "[${name}] ";
        shell = lib.getExe (shellPackageFor box);
      };
    };

  boxType = lib.types.submodule (
    { name, config, ... }:
    {
      options = {
        enable = lib.mkEnableOption "sandbox box ${name}" // {
          default = true;
        };
        backend = lib.mkOption {
          type = lib.types.enum [
            "podman"
            "microvm"
          ];
          default = "podman";
          description = "Runtime backend for this box; podman preserves the original launcher path.";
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
        binds = lib.mkOption {
          type = lib.types.listOf lib.types.str;
          default = [ ];
          description = "Extra host directories bind-mounted read-write into the box.";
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
          default =
            if config.backend == "microvm" then
              [ ]
            else
              [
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
        microvmGcRoot = lib.mkOption {
          type = lib.types.nullOr lib.types.package;
          readOnly = true;
          internal = true;
          description = "GC root for the microvm tools and runner closure.";
        };
      };
      config =
        let
          rendered = mkMicrovm name config;
        in
        {
          spec = if config.backend == "microvm" then rendered.spec else mkSpec name config;
          microvmGcRoot = if config.backend == "microvm" then rendered.gcRoot else null;
        };
    }
  );

  enabledBoxes = lib.filterAttrs (_: box: box.enable) config.bsb.boxes;
  podmanBoxes = lib.filterAttrs (_: box: box.backend == "podman") enabledBoxes;
  microvmRoots = lib.filter (root: root != null) (
    lib.mapAttrsToList (_: box: box.microvmGcRoot) enabledBoxes
  );
  microvmMountAssertions = lib.mapAttrsToList (name: box: {
    assertion = box.roBinds == [ ] && box.binds == [ ] && box.tryBinds == [ ] && box.tryRoBinds == [ ];
    message = "bsb.boxes.${name}: microvm supports only the RO store and one RW workspace; additional mounts are not supported";
  }) (lib.filterAttrs (_: box: box.backend == "microvm") enabledBoxes);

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
    defaultBinds = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = "Host directories bind-mounted read-write into every Podman box, before box.binds.";
    };
    defaultTryBinds = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = "Host directories bind-mounted read-write into every Podman box only when they exist, before box.tryBinds.";
    };
    defaultRoBinds = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = "Files/directories bind-mounted read-only into every Podman box, before box.roBinds.";
    };
    defaultTryRoBinds = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = "Files/directories bind-mounted read-only into every Podman box only when they exist, before box.tryRoBinds.";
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

    home.packages = lib.mkIf (config.bsb.enable && enabledBoxes != { }) (
      [ config.bsb.package ] ++ microvmRoots
    );

    services.podman.enable = lib.mkIf (config.bsb.enable && podmanBoxes != { }) true;

    warnings = lib.optional (enabledBoxes != { } && !config.bsb.enable) ''
      bsb.boxes are defined but bsb.enable is false: no bsb binary will be
      installed and podman will not be enabled. Set bsb.enable = true to
      install bsb with the configured boxes.
    '';

    assertions = [
      {
        assertion = microvm != null;
        message = "bsb: the microvm flake input is required";
      }
      # the box name lands in container names and labels and is a positional CLI
      # argument, so keep it podman/flag safe; "all" is reserved for global selectors
      {
        assertion = lib.all (name: name != "all" && builtins.match "^[a-z0-9][a-z0-9-]*$" name != null) (
          lib.attrNames config.bsb.boxes
        );
        message = "bsb.boxes: box names must match ^[a-z0-9][a-z0-9-]*$ and must not be \"all\", got: ${lib.concatStringsSep ", " (lib.attrNames config.bsb.boxes)}";
      }
    ]
    ++ microvmMountAssertions;
  };
}
