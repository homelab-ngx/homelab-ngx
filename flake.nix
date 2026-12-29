{
  description = "homelab-ngx: a small home server OS that runs services in stacks";

  inputs = {
    # Builds the daemon, dashboard, core extension and dev shells; moved by hand.
    nixpkgs.url = "github:NixOS/nixpkgs/7fd4004d0511991fff3a0524856a9be09e28c5f0";
    # iets, the project's fork: the Nix client the Live Extension carries.
    # flake.lock pins its commit; CONTRIBUTING.md says how to move it.
    iets = {
      url = "github:homelab-ngx/iets/main";
      flake = false;
    };
    # bcdu measures the storage page's folder sizes.
    bcdu.url = "github:ogglord/bcdu";
    bcdu.inputs.nixpkgs.follows = "nixpkgs";
  };

  outputs = inputs: import ./nix inputs;
}
