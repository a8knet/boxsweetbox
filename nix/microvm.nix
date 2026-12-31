{
  microvm,
  pkgs,
  lib,
  name,
  tools,
  userName,
  uid,
  gid,
}:
let
  guestHome = "/home/${userName}";
  guestSSHDir = guestHome + "/.ssh";
  guest =
    if pkgs.stdenv.hostPlatform.system != "x86_64-linux" then
      throw "microvm backend requires x86_64-linux"
    else
      microvm.inputs.nixpkgs.lib.nixosSystem {
        system = pkgs.stdenv.hostPlatform.system;
        modules = [
          microvm.nixosModules.microvm
          ({ ... }: {
            system.stateVersion = pkgs.lib.trivial.release;
            networking.hostName = "bsb-${name}";

            microvm = {
              hypervisor = "qemu";
              optimize.enable = false;
              qemu.serialConsole = true;
              socket = "qmp.sock";
              vcpu = 2;
              mem = 1024;
              interfaces = [ ];
              shares = [
                {
                  tag = "ro-store";
                  source = "/nix/store";
                  mountPoint = "/nix/.ro-store";
                  socket = "store.sock";
                  proto = "virtiofs";
                  readOnly = true;
                }
              ];
            };

            # The launcher adds the bsbworkspace device and user network at
            # runtime. The guest mount point is fixed at /workspace.
            fileSystems."/workspace" = {
              device = "bsbworkspace";
              fsType = "virtiofs";
              options = [
                "rw"
                "x-systemd.device-timeout=10s"
              ];
            };
            systemd.tmpfiles.rules = [ "d /workspace 0755 root root -" ];

            networking.useDHCP = true;
            networking.firewall.allowedTCPPorts = [ 22 ];
            services.openssh.enable = true;
            services.openssh.settings = {
              KbdInteractiveAuthentication = false;
              PasswordAuthentication = false;
              PermitRootLogin = "no";
              PermitUserEnvironment = true;
              # This key-only ephemeral guest does not need PAM sessions.
              # Avoiding PAM also keeps its defaults from overwriting the
              # per-user environment file read by sshd.
              UsePAM = false;
            };

            users.groups.users.gid = gid;
            users.users.${userName} = {
              isNormalUser = true;
              # OpenSSH rejects "!" accounts with UsePAM=no; "*" disables
              # password login without marking the account as locked.
              hashedPassword = "*";
              inherit uid;
              group = "users";
              home = guestHome;
              # SSH remote commands use POSIX quoting; enter selects the box shell.
              shell = pkgs.runtimeShell;
            };
            environment.systemPackages = [ tools ];

            # The private key remains in the launcher's mode-0600 runtime
            # directory. Only the public key and environment credential cross
            # the VM boundary.
            systemd.services.bsb-credentials = {
              before = [ "sshd.service" ];
              wantedBy = [ "sshd.service" ];
              serviceConfig = {
                Type = "oneshot";
                ImportCredential = [
                  "bsb_ssh_pub"
                  "bsb_env"
                ];
              };
              script = ''
                if ! id -u ${lib.escapeShellArg userName} >/dev/null 2>&1; then
                  echo ${lib.escapeShellArg ("bsb: guest user " + userName + " does not exist")} >&2
                  exit 1
                fi
                install -d -m 700 -o ${lib.escapeShellArg userName} -g users ${lib.escapeShellArg guestSSHDir}
                install -m 600 -o ${lib.escapeShellArg userName} -g users \
                  "$CREDENTIALS_DIRECTORY/bsb_ssh_pub" ${lib.escapeShellArg (guestSSHDir + "/authorized_keys")}
                install -m 600 -o ${lib.escapeShellArg userName} -g users \
                  "$CREDENTIALS_DIRECTORY/bsb_env" ${lib.escapeShellArg (guestSSHDir + "/environment")}
              '';
            };
            systemd.services.sshd.requires = [ "bsb-credentials.service" ];
            systemd.services.sshd.after = [ "bsb-credentials.service" ];
          })
        ];
      };
  runner = guest.config.microvm.declaredRunner;
  # Keep both the package profile and the generated runner alive while any
  # home-manager generation references this root.
  gcRoot = pkgs.runCommand "bsb-${name}-microvm-gc-root" { } ''
    mkdir -p $out
    ln -s ${tools} $out/tools
    ln -s ${runner} $out/runner
  '';
in
{
  inherit runner gcRoot;
}
