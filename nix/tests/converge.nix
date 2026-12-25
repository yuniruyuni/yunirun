# yunirun を実際の NixOS 上で動かす e2e テスト。
#
# 単体テストでは押さえられない部分を確かめる。ここで検証するのは、これまで
# 実際に本番で踏んだ事柄そのもの:
#
#   - converge がユーザ・DB・秘密・unit を作れるか
#   - 秘密の権限が意図どおりか (runtime は owner パスワードを読めない)
#   - アプリを追加しても既存の割り当てが動かないか
#   - 収束が冪等か
#
# これらは systemd・PostgreSQL・podman が揃った実機でないと確かめられない。
{ pkgs, self, ... }:

let
  haproxyImage = import ./haproxy-image.nix { inherit pkgs; };
  gpuUUID = "GPU-01234567-89ab-cdef-0123-456789abcdef";
  appImage = pkgs.dockerTools.buildImage {
    name = "localhost/fixture";
    tag = "current";
    copyToRoot = pkgs.buildEnv {
      name = "fixture-root";
      paths = [ pkgs.busybox (pkgs.writeTextDir "www/ready" "serving") ];
    };
    # CDI の印が期待と異なる場合は ready にならない。
    config.Cmd = [ "/bin/sh" "-ec" ''
      test "$CDI_MARKER" = "$EXPECTED_CDI"
      exec /bin/httpd -f -p 3000 -h /www
    '' ];
  };
  # 外部レジストリのみ代替。タグ付け・unit・ヘルスチェックは実物を使う。
  registry = pkgs.writeShellScriptBin "podman" ''
    set -eu
    case "$1" in
      login) exit 0 ;;
      pull)
        /run/current-system/sw/bin/podman load -i ${appImage}
        exec /run/current-system/sw/bin/podman tag localhost/fixture:current "$4" ;;
      *) exec /run/current-system/sw/bin/podman "$@" ;;
    esac
  '';
in
pkgs.testers.runNixOSTest {
  name = "yunirun-converge";

  nodes.machine = { config, pkgs, ... }: {
    imports = [ self.nixosModules.default ];

    # テスト用のホスト鍵。実運用では ssh のホスト鍵から導く。
    system.activationScripts.testAgeKey = ''
      mkdir -p /var/lib/agenix
      if [ ! -f /var/lib/agenix/age-key.txt ]; then
        ${pkgs.age}/bin/age-keygen -o /var/lib/agenix/age-key.txt 2>/dev/null
      fi
    '';

    # ホストの PostgreSQL は要らない。DB はアプリごとにコンテナで立てる。
    # このテストのアプリはどれも DB を宣言していないので、DB 側は
    # database.nix が受け持つ。

    # 認可リストが実際に auth_id へ落ちることを見たいので opkssh を有効にする。
    # yunirun 側は services.opkssh.authorizations を書くだけなので、これが
    # 無いと生成物を確かめられない。
    services.openssh.enable = true;
    services.opkssh.enable = true;

    # HAProxy のログをコンソールへ流さない。
    #
    # nixos テストのドライバはコマンドの出力をコンソール越しに読む。converge が
    # HAProxy を読み直すと、その瞬間に backend has no server available が
    # 出力へ割り込み、ドライバが結果を base64 として復号できずに落ちる
    # (Incorrect padding)。journal には残るので調査には困らない。
    services.journald.extraConfig = "ForwardToConsole=no";

    # 判定をゲストの中で行うために使う。
    environment.systemPackages = [ pkgs.jq pkgs.age pkgs.curl ];

    # VM に外向きのネットワークが無いので、image を事前に読み込ませる。
    systemd.services.load-haproxy-image = {
      wantedBy = [ "yunirun-converge.service" ];
      before = [ "yunirun-converge.service" ];
      path = [ pkgs.podman ];
      serviceConfig = {
        Type = "oneshot";
        RemainAfterExit = true;
        ExecStart = "${pkgs.podman}/bin/podman load -i ${haproxyImage}";
      };
    };

    # 実 GPU は使わず、Podman が指定された CDI を解決したことを確認する。
    environment.etc."cdi/fixture.json".text = builtins.toJSON {
      cdiVersion = "0.5.0";
      kind = "nvidia.com/gpu";
      devices = [ { name = gpuUUID; containerEdits.env = [ "CDI_MARKER=alpha" ]; } ];
    };

    services.yunirun = {
      enable = true;
      domain = "example.test";
      haproxyImage = "localhost/haproxy-test:latest";
      # アプリ側の秘密を復号する鍵。テストスクリプトが作る。
      secretsKeyPath = "/var/lib/yunirun-secrets-key.txt";
      apps = {
        # 認可先は必ず明示する。導出は無い。
        alpha = {
          repo = "example/alpha";
          nvidiaGPU = gpuUUID;
          principal = "repo:example/alpha:ref:refs/heads/main";
        };
        # job に environment が付くと後半が変わり、sub claim を
        # カスタマイズしていると前半も変わる。どちらもそのまま書ける。
        beta = {
          repo = "example/beta";
          principal = "repo:example@42/beta@7:environment:production";
        };
      };
    };

    virtualisation = {
      memorySize = 3072;
      diskSize = 6144;
    };
  };

  testScript = ''
    # converge は端末を握ったまま子プロセスを起こす。それが後から書き込むと
    # ドライバがコマンド出力を base64 として復号できずに落ちる
    # (Incorrect padding)。中身とは無関係に落ちるので、標準入出力を端末から
    # 切り離して呼ぶ。失敗したときの診断はファイルに残す。
    def converge(m, cmd="yunirun converge"):
        m.succeed(
            cmd + " </dev/null >/tmp/converge.log 2>&1"
            " || { cat /tmp/converge.log; exit 1; }"
        )

    # 計測用 listener のポート。render.MetricsPort と揃える。
    METRICS = 8098

    def wait_converge(m):
        # 落ちた理由は journal にしか出ない (コンソールへは流していない)。
        try:
            m.wait_for_unit("yunirun-converge.service")
        except Exception:
            m.execute("journalctl -u yunirun-converge.service -b --no-pager | tail -60 >&2")
            raise

    wait_converge(machine)

    with subtest("ユーザが作られる"):
        machine.succeed("id yunirun-alpha")
        machine.succeed("id yunirun-beta")

    with subtest("宣言した認可先がそのまま auth_id に落ちる"):
        machine.succeed(
            "grep -qF 'yunirun-alpha repo:example/alpha:ref:refs/heads/main'"
            " /etc/opk/auth_id"
        )
        machine.succeed(
            "grep -qF 'yunirun-beta repo:example@42/beta@7:environment:production'"
            " /etc/opk/auth_id"
        )

    with subtest("repo から認可先を作らない"):
        # かつては repo から repo:<owner>/<repo>:ref:refs/heads/main を
        # 導出していた。beta の repo は example/beta なので、導出が残って
        # いればこの文字列が現れる。認可を勝手に広げないことを見る。
        machine.succeed("! grep -qF 'repo:example/beta:ref' /etc/opk/auth_id")

    with subtest("DB は宣言が無ければ作られない"):
        # マニフェストをまだ受け取っていないので database の宣言も無い。
        # 使わないアプリに DB を作ると消し忘れた資源が溜まる。
        #
        # 判定はゲストの中で完結させる。出力を持ち帰って照合すると、
        # ドライバとの受け渡しが稀に壊れたときに、中身ではなく経路のせいで
        # 落ちる (実際 MAo= という base64 のまま返って落ちたことがある)。
        machine.succeed(
            "! sudo -u postgres psql -tAc"
            " \"select 1 from pg_database where datname='alpha'\" | grep -q 1"
        )

    with subtest("unit が置かれる"):
        machine.succeed("test -f /var/lib/yunirun-apps/alpha/.config/containers/systemd/alpha-blue.container")
        machine.succeed("test -f /var/lib/yunirun-apps/alpha/.config/containers/systemd/alpha-green.container")
        machine.succeed("test -f /var/lib/yunirun-apps/beta/.config/containers/systemd/beta-blue.container")

    with subtest("HAProxy がコンテナとして起動する"):
        # distribution のパッケージではなくコンテナで動かす。配信経路に残る
        # 最後の「その distribution のもの」だった。
        machine.wait_for_unit("yunirun-haproxy.service")
        machine.succeed("podman ps --format '{{.Names}}' | grep -qx yunirun-haproxy")

    with subtest("HAProxy は書いた設定を実際に配っている"):
        # 設定を書くだけで読み直させないと、ディスク上の内容と動いている
        # 内容が食い違ったまま気付けない。宣言したアプリの frontend が
        # 実際に listen されていることで確かめる。
        for app in ["alpha", "beta"]:
            machine.succeed(f"grep -q 'frontend {app}_in' /etc/yunirun/haproxy.cfg")
        machine.wait_until_succeeds("ss -tln | grep -q 127.0.0.1:8100")
        machine.wait_until_succeeds("ss -tln | grep -q 127.0.0.1:8110")

    with subtest("各系の生死が計測の口から見える"):
        # HAProxy は各バックエンドを health check しているので、どの系が
        # 落ちているかを既に知っている。それが外から見えないと、CDN が古い
        # 応答を返している間オリジンの停止に気付けない。
        machine.wait_until_succeeds(
            f"curl -sf -o /dev/null http://127.0.0.1:{METRICS}/metrics"
        )
        out = machine.succeed(f"curl -s http://127.0.0.1:{METRICS}/metrics")
        assert "haproxy_server_status" in out, "系ごとの状態が出ていない"
        assert "haproxy_backend_http_responses_total" in out, "応答数が出ていない"
        for app in ["alpha", "beta"]:
            assert f'proxy="{app}_out"' in out, f"{app} が計測に出ていない"

    with subtest("計測の口はアプリへ繋がない"):
        # ここは計測専用。アプリへの経路を兼ねると、意図しない口が増える。
        machine.succeed(f"test 404 = $(curl -s -o /dev/null -w %{{http_code}} http://127.0.0.1:{METRICS}/)")

    with subtest("収束は冪等"):
        # 比較もゲストの中で行う。中身をドライバへ運ぶ必要が無い。
        machine.succeed("cp /var/lib/yunirun/allocations.json /tmp/before.json")
        converge(machine, "systemctl restart yunirun-converge.service")
        machine.succeed(
            "cmp -s /tmp/before.json /var/lib/yunirun/allocations.json"
            " || { echo '再実行で割り当てが変わった'; diff /tmp/before.json"
            " /var/lib/yunirun/allocations.json; exit 1; }"
        )

    with subtest("前提が実際の環境で成り立っている"):
        # yunirun は外部システムの挙動に多く依存している。実際に踏んだ不具合の
        # 大半は「外部の仕様を知らなかった」ことに起因していた。前提を明示して、
        # それが常識的なシステム構成で成り立つことをここで確かめる。
        machine.succeed("yunirun doctor")
        # アプリのユーザとしても検査する。ファイルの到達性や XDG_RUNTIME_DIR は
        # ユーザによって変わる。
        machine.succeed("yunirun doctor --app alpha")

    with subtest("アプリを足しても既存の割り当てが動かない"):
        # 名前順のインデックスから導出していた頃、アルファベット順で前に入る
        # 名前を足すと既存アプリの uid とポートが全てずれた。稼働中の
        # コンテナは旧ポートのままで HAProxy は新ポートを見るため停止する。
        led = "/var/lib/yunirun/allocations.json"
        machine.succeed(f"jq -S '.entries.alpha' {led} > /tmp/alpha-before.json")
        machine.succeed(
            "sed -i 's|\"alpha\":|\"aaa\": \"example/aaa\", \"alpha\":|'"
            " /etc/yunirun/config.json"
        )
        converge(machine)

        # 既存の割り当てが 1 バイトも動いていないこと。
        machine.succeed(
            f"jq -S '.entries.alpha' {led} > /tmp/alpha-after.json;"
            " cmp -s /tmp/alpha-before.json /tmp/alpha-after.json"
            " || { echo '既存の割り当てが動いた';"
            " diff /tmp/alpha-before.json /tmp/alpha-after.json; exit 1; }"
        )
        # 新規アプリが既存の番号を奪っていないこと。
        machine.succeed(
            f"test \"$(jq '.entries.aaa.UID' {led})\""
            f" != \"$(jq '.entries.alpha.UID' {led})\""
        )

    with subtest("宣言から消すと止まる"):
        # 経路は宣言から生成しているので勝手に消えるが、コンテナは
        # Restart=always の user unit なので誰も止めない。外からは 404 なのに
        # 中では動いてポートを掴んだままになる。経路と揃えて止める。
        machine.succeed("loginctl show-user yunirun-aaa -p Linger | grep -q yes")
        machine.succeed(
            "sed -i 's|\"aaa\": \"example/aaa\", ||' /etc/yunirun/config.json"
        )
        converge(machine)
        machine.succeed("! loginctl show-user yunirun-aaa -p Linger | grep -q yes")
        machine.succeed("! grep -q 'frontend aaa_in' /etc/yunirun/haproxy.cfg")

    with subtest("アプリ側の秘密は暗号文のまま運ばれ converge が復号する"):
        # 受信者鍵はホスト鍵とは別に持つ。ホスト鍵は ssh のホスト鍵から
        # 導いているので、ホストを作り直すと全アプリで暗号化し直しになる。
        machine.succeed("age-keygen -o /var/lib/yunirun-secrets-key.txt 2>/dev/null")
        machine.succeed("chmod 400 /var/lib/yunirun-secrets-key.txt")
        pub = machine.succeed("yunirun recipient").strip()
        assert pub.startswith("age1"), f"公開鍵を取れない: {pub}"

        # deploy が置いた状態を作る。deploy はアプリのユーザなので鍵を持たず、
        # 暗号文を置くことしかできない。
        machine.succeed("mkdir -p /run/yunirun/alpha/inbox/secrets")
        machine.succeed(
            f"printf %s 's3cret-value' | age -a -r {pub}"
            " > /run/yunirun/alpha/inbox/secrets/API_TOKEN.age"
        )
        converge(machine)
        machine.succeed(
            "grep -qx 'API_TOKEN=s3cret-value'"
            " /var/lib/yunirun-env/alpha/runtime.env"
        )

    with subtest("秘密は再起動を跨いで残る"):
        # 暗号文が inbox (tmpfs) にしか無いと、再起動後の収束で秘密が消え、
        # アプリが設定を失ったまま起動してしまう。
        machine.succeed("rm -rf /run/yunirun/alpha/inbox")
        machine.succeed("rm -f /var/lib/yunirun-env/alpha/runtime.env")
        converge(machine)
        machine.succeed(
            "grep -qx 'API_TOKEN=s3cret-value'"
            " /var/lib/yunirun-env/alpha/runtime.env"
        )

    with subtest("アプリ側で消した秘密はホストからも消える"):
        # 差分で足すだけにすると、消したはずの値が環境変数に残り続ける。
        machine.succeed("mkdir -p /run/yunirun/alpha/inbox/secrets")
        converge(machine)
        machine.succeed("test ! -f /var/lib/yunirun-env/alpha/runtime.env")
        machine.succeed("test ! -e /var/lib/yunirun/appsecrets/alpha/API_TOKEN.age")

    import json
    import shlex

    def deploy(app, health="/ready"):
        uid = machine.succeed(f"id -u yunirun-{app}").strip()
        env = {"EXPECTED_CDI": "alpha"} if app == "alpha" else {}
        payload = json.dumps({"manifest": json.dumps({"app": {"health": health, "env": env}})})
        return (
            f"printf %s {shlex.quote(payload)} | systemd-run --uid {uid}"
            f" --setenv XDG_RUNTIME_DIR=/run/user/{uid}"
            " --setenv PATH=${registry}/bin:/run/wrappers/bin:/run/current-system/sw/bin"
            " --pipe --wait --quiet --collect /run/current-system/sw/bin/yunirun deploy vm"
        )

    def serving(port):
        machine.wait_until_succeeds(f"curl -sf http://127.0.0.1:{port}/ready | grep -qx serving", timeout=90)

    with subtest("CLI と共有 unit は同じバイナリを使用"):
        machine.succeed('systemctl show -p ExecStart yunirun-converge | grep -F "$(realpath $(which yunirun)) converge --service"')
        machine.succeed(deploy("alpha"))
        serving(8100)

    with subtest("age の暗号文でないものは受け付けない"):
        machine.succeed("mkdir -p /run/yunirun/alpha/inbox/secrets")
        machine.succeed(
            "printf %s 'plain' > /run/yunirun/alpha/inbox/secrets/OOPS.age"
        )
        machine.fail("yunirun converge </dev/null >/tmp/converge.log 2>&1")
        # 共有 unit は別のアプリを巻き込まず、失敗したアプリを成功一覧に含めない。
        converge(machine, "systemctl restart yunirun-converge.service")
        machine.succeed(
            'jq -e \'.succeeded | index("beta") != null and index("alpha") == null\' '
            '/run/yunirun/converged.json'
        )
        machine.fail(deploy("alpha", "/broken") + " >/tmp/rejected 2>&1")
        machine.succeed("grep -F 'alpha の収束に失敗' /tmp/rejected")
        machine.succeed(deploy("beta"))
        serving(8110)
        serving(8100)
        machine.fail("yunirun doctor --app alpha")
        machine.succeed("yunirun doctor --app beta")
        machine.succeed("yunirun usage --once | grep -F 'app=\"alpha\"} 1'")
        machine.succeed("rm -rf /run/yunirun/alpha/inbox/secrets")
        machine.succeed(deploy("alpha"))
        serving(8100)
        machine.succeed("yunirun doctor")
        machine.succeed("yunirun usage --once | grep -F 'app=\"alpha\"} 0'")

    with subtest("共有失敗・古い結果・破損結果を成功と誤認しない"):
        unit = "yunirun-converge.service"
        result = "/run/yunirun/converged.json"
        machine.succeed(f"cp {result} /tmp/old-result")
        machine.succeed("mkdir -p /run/systemd/system/yunirun-converge.service.d; echo -e '[Service]\\nExecStartPre=/run/current-system/sw/bin/false' > /run/systemd/system/yunirun-converge.service.d/test.conf; systemctl daemon-reload")
        machine.fail(deploy("beta"))
        machine.succeed(f"systemctl is-failed {unit}")
        machine.succeed("yunirun usage --once | grep -F 'scope=\"shared\"' | grep ' 1$'")
        machine.succeed("rm /run/systemd/system/yunirun-converge.service.d/test.conf; systemctl daemon-reload")
        converge(machine, f"systemctl restart {unit}")
        machine.succeed(f"cp /tmp/old-result {result}")
        machine.fail("yunirun doctor --app beta")
        machine.succeed(f"echo corrupt > {result}")
        machine.fail("yunirun doctor --app beta")
        converge(machine, f"systemctl restart {unit}")
        machine.succeed("yunirun doctor")

    with subtest("止めるだけで消さない"):
        # 宣言の書き間違いでデータが飛ぶのは割に合わない。片付けは
        # yunirun remove が明示的に行う。
        machine.succeed("id yunirun-aaa")
        machine.succeed("test -d /var/lib/yunirun-apps/aaa")
        machine.succeed(f"jq -e '.entries.aaa' {led}")

    with subtest("remove は宣言に残っているものを拒む"):
        # 消しても次の収束が作り直すので意味が無く、その間だけ落ちる。
        machine.fail("yunirun remove alpha")

    with subtest("remove は実体を片付けるが DB は残す"):
        machine.succeed("yunirun remove aaa")
        machine.fail("id yunirun-aaa")
        machine.succeed("test ! -d /var/lib/yunirun-apps/aaa")
        machine.succeed("! grep -q yunirun-aaa /etc/subuid")
        machine.succeed(f"! jq -e '.entries.aaa' {led}")
  '';
}
