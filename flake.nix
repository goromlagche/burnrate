{
  description = "Claude Code, Codex, OpenCode and agy cost and quota in your status bar";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" "x86_64-darwin" "aarch64-darwin" ];
      forAll = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      version = "0.4.10";
    in
    {
      packages = forAll (pkgs: rec {
        burnrate = pkgs.buildGoModule {
          pname = "burnrate";
          inherit version;
          src = self;
          vendorHash = null; # no dependencies outside the standard library
          env.CGO_ENABLED = "0";
          ldflags = [ "-s" "-w" "-X main.buildVersion=v${version}" ];
          nativeCheckInputs = [ pkgs.sqlite ]; # the OpenCode tests call sqlite3
          meta = {
            description = "Claude Code, Codex, OpenCode and agy cost and quota in your status bar";
            homepage = "https://github.com/goromlagche/burnrate";
            license = pkgs.lib.licenses.mit;
            mainProgram = "burnrate";
          };
        };
        default = burnrate;
      });
    };
}
