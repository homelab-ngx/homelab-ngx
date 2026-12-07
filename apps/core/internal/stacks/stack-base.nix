# The base of every stack built from manifest version 7: what running as a
# homelab stack needs, so a stack's repo carries only its own services. The
# daemon builds it together with the stack's nixosModules.default and a
# module that sets the hostname (the installed stack name) and the time zone
# (the host's). Also exported as the homelab flake's nixosModules.stack-base.
{
  config,
  lib,
  pkgs,
  ...
}:
{
  # Every service reads /run/secrets/env last: the env values the operator
  # set on the host override the ones the stack's flake gives. systemd lets an
  # EnvironmentFile= override Environment=; "-" makes a missing file fine.
  options.systemd.services = lib.mkOption {
    type = lib.types.attrsOf (
      lib.types.submodule {
        config.serviceConfig.EnvironmentFile = lib.mkAfter [ "-/run/secrets/env" ];
      }
    );
  };

  config = {
    boot.isContainer = true;
    # nspawn mounts /run, /dev/shm and friends; inside the stack's user
    # namespace they cannot be remounted, and without this an in-place update
    # fails and the host restarts the stack instead.
    system.activationScripts.specialfs = lib.mkForce "";

    # The host hands in the address, gateway and DNS for host0 as a networkd
    # file bound at /run/systemd/network.
    networking.useHostResolvConf = false;
    networking.useDHCP = false;
    networking.useNetworkd = true;
    services.resolved.enable = true;

    # The host writes the stack's hosts file (localhost, its own name, host,
    # and each linked stack) into a directory bound at /run/homelab/net.
    environment.etc.hosts.source = lib.mkForce "/run/homelab/net/hosts";
    assertions = [
      {
        assertion = config.networking.extraHosts == "";
        message = "/etc/hosts belongs to the host; remove networking.extraHosts from the stack module";
      }
    ];

    # A stack with discovery protocols gets the host's relay binary bound
    # at /run/homelab/stack-relay and its config in /run/homelab/net
    # (relay.json). The relay brings LAN searches into the stack and its
    # answers and announcements out. With SSDP it gives the stack the
    # host's LAN address on a dummy interface, homelab-lan, before the
    # stack's services start, and moves the LAN's connections to the
    # stack's own address onto it, so a DLNA server's stream URLs name an
    # address the LAN can reach.
    systemd.services.homelab-stack-relay = {
      description = "Relay the LAN's discovery multicast for this stack";
      wantedBy = [ "multi-user.target" ];
      before = [ "network.target" ];
      wants = [ "network.target" ];
      unitConfig.ConditionPathExists = "/run/homelab/stack-relay";
      serviceConfig = {
        ExecStart = "/run/homelab/stack-relay -config /run/homelab/net/relay.json -ip ${pkgs.iproute2}/bin/ip -nft ${pkgs.nftables}/bin/nft";
        # Ready once the dummy interface is set up, or at once without one.
        Type = "notify";
        TimeoutStartSec = 15;
        Restart = "always";
        RestartSec = 5;
      };
    };

    # A stack that keeps state across NixOS releases sets its own.
    system.stateVersion = lib.mkDefault "26.11";
  };
}
