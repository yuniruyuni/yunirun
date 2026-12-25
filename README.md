# yunirun

`yuniruyuni.net` の VPS 上でコンテナ化したアプリを動かすための小さなデプロイシステム。

Cloud Run から移行するために作った。**NixOS に依存しない**独立したツールで、
NixOS 側にはこれを設置・設定するモジュールがあるだけ。

## 何をするか

```
GitHub Actions (アプリ repo)
  │  opkssh で短命の SSH 証明書を取得 (長期の秘密鍵を置かない)
  ▼
yunirun deploy <sha>        ← アプリの deploy ユーザとして実行
  │  GHCR から pull → schema 適用 → blue/green を片方ずつ入替
  ▼
HAProxy がヘルスチェックで振り分けを追従
  ▼
cloudflared → 公開ホスト名
```

## 設定がどこにあるか

**3 層に分かれている。** 情報を持つべき場所に持たせるのが設計の中心。

### 1. システム側 (NixOS の宣言)

取り込みの意思決定だけ。**アプリ側が自分を勝手に取り込ませることはできない。**

```nix
services.yunirun.apps.fighter = {
  repo = "yuniruyuni/FighterNotes";
  # opkssh に渡す identity。GitHub OIDC の sub と完全一致させる。
  #   gh api repos/<owner>/<repo>/actions/oidc/customization/sub
  principal = "repo:yuniruyuni@85034901/FighterNotes@1313852776:ref:refs/heads/main";
};
```

`principal` は省略できない。かつては repo から導出していたが、その形が
正しいのは「2026-07-15 より前に作られ、immutable subject claim へ opt-in
しておらず、environment も使わない」場合だけになった。導出が当たるかどうかが
リポジトリの生い立ちで決まる状態は、間違えたときに `Permission denied` としか
出ないため、書かせる方を選んでいる。

モジュールはここから 2 つのものを作る。**認可 (`/etc/opk/auth_id`)** と、
yunirun 本体が読む **`/etc/yunirun/config.json`**。後者に principal は
入らない。認可は NixOS 側の仕事で、yunirun が知る必要がない。

```json
{
  "domain": "yuniruyuni.net",
  "apps": { "fighter": "yuniruyuni/FighterNotes" }
}
```

#### NVIDIA GPU（任意、ホスト管理）

`services.yunirun.apps.example.nvidiaGPU = "GPU-01234567-89ab-cdef-0123-456789abcdef";`
のように、実行先の CDI に登録済みの物理 UUID を 1 個だけ指定する。
JSON では `"nvidiaGPUs": {"example": "GPU-…"}`。未指定ならデバイスを追加しない。
同じ UUID を複数アプリに割り当てる指定、番号、all、パスは受け付けない。
アプリ本体の blue/green は同じ GPU を共有する（VRAM の予約・分割はない）。
DB、migration、定期処理、runner には追加しない。アプリの宣言からは指定できない。

事前に **Podman が動く OS** で、管理者が管理する
`nvidia.com/gpu=GPU-…` の CDI 定義（共通編集・hook を含む）と
rootless ユーザの権限を確認する。VM 外の CDI は使えない。
対象以外の GPU や広いホストマウントを含む定義は使わない。
CUDA なら対象ノード、ctl、uvm、ドライバの libcuda.so.1、監視用の NVML と
nvidia-smi がコンテナ内で利用できることを確かめる。これはホストのアクセス制御を
代替しない。yunirun は権限・グループ・VM の割当を変更しない。

CDI が解決できないとアプリの CPU 切り戻しより前に起動が失敗する。
有効化・解除は設定変更後に対象を通常どおり再配備し、両色の入れ替えを確認する。
解除時は入れ替えが済むまでホスト側の定義を残す。

### 2. yunirun が導出するもの

uid/gid、ホストポート、unit 名、HAProxy backend 名、DB 名、ロール名、
そして DB パスワード。

**アプリが知る必要も宣言する必要もない、純粋なホスト側の事情。**

これらを人が書くと番号を重複させる。この設定を手書きしていた時期に uid を
既存ユーザと衝突させ、グループが共有されてしまったことがあった (発見して修正済み)。
`internal/alloc` に閉じ込めて名前から一意に導出し、人が触れないようにしてある。
重複しないことと、NixOS が動的割り当てに使う帯を避けることはテストで固定した。

DB パスワードは yunirun が生成する。この値はマシンの外に出る必要が無いので、
人が管理する理由が無い。ホスト鍵と管理者鍵に対して age 暗号化して保存する。

### 3. アプリリポジトリ (`yunirun.jsonc`)

アプリだけが知っていること。**多くのアプリでは不要**で、既定値で足りる。

```jsonc
{
  // 既定は 3000 / "/health"。nginx のように PORT を見ないものだけ書く
  "app": { "port": 80, "health": "/" },

  "workloads": {
    "migration": { "image": "fighter-migration" },
    "cleanup": {
      "schedule": "02:23",
      "args": ["--batch=cleanup"],
      // app.env はワークロードにも渡る。違う値が要るものだけここに書く。
      "env": { "PGPOOL_MAX": "1", "CLEANUP_BATCH_SIZE": "500" }
    }
  }
}
```

ファイルを置くアプリ (アップロードを受けるものなど) は永続領域を宣言する。

```jsonc
{
  // 既定は false。宣言しなければ生成物は 1 バイトも変わらない
  "app": { "data": true }
}
```

宣言すると converge が `/var/lib/yunirun-data/<app>` をアプリの uid 所有・
0700 で作り、blue と green の両方に `/data` として見せる (`DATA_DIR=/data`
も渡す)。定期実行のワークロードにも同じものを渡すが、root 側で動く
migration には渡さない。コンテナの書き込み可能な層は image を入れ替える
たびに捨てられるので、そこに置いたファイルはデプロイで消える。

`:U` は付けない。podman は起動のたびに中身を再帰的に chown するので、
ファイルが溜まるほど起動が遅くなる。rootless ではコンテナの root がアプリの
uid に写るため、最上段をその uid 所有にしておけば合わせ直すものが生じない。
その代わり、**コンテナの root で書く前提になる。** image が `USER` で root
以外に落としていると subuid に写って書けない。

ホームの外に置くので、DB と同じく `rename` は新しい名前へ移し、`remove` は
既定で残す (`--drop-data` で消す)。残すときは最上段を root 専用に戻す。
台帳から外した uid は次のアプリへ振り直されうるため。宣言から外しても
converge は消さない。

秘密は `secrets/<ENV_NAME>.age` というファイル名自体が宣言を兼ねるので、
ここに列挙しない。deploy が暗号文のまま運び、converge は全件を復号できた場合だけ
保存分を更新する。復号できなければ前回の保存分は残るが、そのアプリの deploy は
失敗する。inbox に残る暗号文は正しい宛先に暗号化し直して再デプロイする。

共有の systemd unit は `yunirun converge --service` を使う。アプリ単位の失敗は
journal に記録し、共有処理の完了後に成功したアプリ名と unit の起動 ID を
`/run/yunirun/converged.json` に公開する。deploy は今回の結果に自分が含まれる
場合だけ続行する。共有処理の失敗は全 deploy の失敗になる。全件の成否を終了コードで
調べるには `yunirun converge` を直接実行する。NixOS 以外では更新時にバイナリと
一緒に unit も更新すること。

`doctor` は共有 unit の状態・起動 ID と成功一覧を照合する。監視有効時は
`usage` が同じ判定を `yunirun_converge_failed{scope,app}` に出す。共有失敗や
結果の欠落は shared、個別失敗は app ごとに通知する。修正後は共有 unit を
再実行する（直接実行は unit の結果を更新しない）。

暗号化の宛先は `yunirun recipient` で表示できる。

```sh
age -a -r "$(ssh yuniruyuni.net sudo yunirun recipient)" \
  > secrets/BETTER_AUTH_SECRET.age
```

この鍵はホスト鍵とは別に持つ。ホスト鍵は ssh のホスト鍵から導いているので
ホストを作り直すと変わるが、アプリのリポジトリにある暗号文は人が暗号化した
もので、鍵が変わると全アプリで暗号化し直しになる。

**マニフェストはデプロイ時に運ばれる。** VPS が GitHub を取りに行かないので、
private リポジトリでも認証情報を置かずに済む。

## 設計上の決めごと

- **コンテナは 127.0.0.1 にのみ publish する。** 外部からの到達は Cloudflare
  Tunnel 経由に限る
- **PostgreSQL へは Unix ソケットで繋ぐ。** コンテナは独立した netns に置き、
  TCP を使わないことでホストの loopback 上の他サービスへ到達できないようにする
- **HAProxy もコンテナで動かす。** distribution のパッケージに依存すると、
  そこだけ移植性が切れる。設定は converge が生成し、`podman kill --signal USR2`
  で読み直させる
- **各系の生死は計測の口から見える。** `127.0.0.1:8098/metrics` に HAProxy の
  Prometheus exporter を出す。CDN が古い応答を返している間、外から叩いても
  オリジンの停止には気付けない
- **計測基盤も yunirun が持つコンテナ。** Prometheus・Loki・Alloy・Grafana を
  Quadlet で立て、設定も converge が生成する。取り込み対象は HAProxy の
  exporter だけでよく、そこに全アプリの応答が集まっているのでアプリ側に
  計装が要らない。ログは journald を読むので、こちらもアプリ側の変更が要らない
- **秘密の値は unit ファイルに書かない。** unit にはパスだけを置く
- **復号した値はディスクに置く。** 以前は tmpfs に置いていたが、unit が
  `EnvironmentFile=` で参照するため、再起動で消えると起動そのものが失敗した。
  converge との間に順序関係を張れない (アプリはユーザ unit、converge は
  システム unit) ので、順序ではなく依存を消した。age の識別鍵が既に平文で
  ディスク上にある以上、ディスクを読める者は今でも全ての秘密を復号できる
- **ヘルスチェックは Host ヘッダを送る。** `option httpchk` の既定は HTTP/1.0
  かつ Host 無しで、Host で振り分けるアプリはそれを 404 にする。curl は常に
  Host を送るため手元の確認では 200 に見え、原因が分かりにくい
- **古い image は片付ける。** pull するだけで消していなかったため、デプロイの
  たびに増え続けていた (実測で 1 アプリ 47 個 4.2GB、root 側 107 個 40GB、
  うち 93% が未使用)。新しい 3 世代を残して消す。片付けるのは healthy を
  待った後で、戻り先を先に消さない
- **subuid/subgid は activation の中で戻す。** NixOS の activation は
  `/etc/subuid` を宣言から作り直し、yunirun が足した行を消す。converge が
  後から戻す形にしていたところ、ホストの再起動で converge より先にユーザの
  unit が起動し、podman が行の無い状態でユーザ名前空間を作った。名前空間は
  作った時点の写像のまま残るので、行が戻った後も非 root の image (uid 65532
  など) が展開できなかった。モジュールは activation の `users` の直後に
  `yunirun subids` を走らせて台帳どおりの行を戻す。番号は台帳が持ち評価時に
  読めないので、`users.users.<name>.subUidRanges` では宣言しない
- **名前空間は実物を見る。** converge はアプリごとに
  `podman unshare cat /proc/self/uid_map` で実際の写像を読み、割り当てた範囲が
  張られていなければ `podman system migrate` で作り直してユーザの
  インスタンスを入れ直す。`yunirun doctor` も同じものを検査する。`/etc/subuid`
  に行があることは、podman がそれを使っていることを意味しない
- **生成物は決定的。** 内容が同じなら毎回同じ文字列になる。そうでないと
  converge のたびに unit が書き換わり無用な再起動を招く

## 外部の監視との連携

converge は /run/yunirun/<app>/app.json に server・singleton と、timer のある workload 名の配列 scheduled（migration は除外）を公開する。ホストはこれを使い、converge の後に非同期で監視を設定できる。通常の設定で root が doctor を実行すると、ホストが /etc/yunirun/check-monitoring を設置している場合だけその検査も実行する。引数は対象アプリ名（全件なら空文字）。デプロイ経路は監視先の可用性に依存しない。

## コマンド

| | 実行主体 | 頻度 | 内容 |
|---|---|---|---|
| `yunirun install` | root | 据え付け時 | NixOS 以外のホストへ unit と許可を置く |
| `yunirun converge` | root | 設定変更時 | 宣言されたアプリ一覧に実体を一致させる |
| `yunirun deploy <sha>` | アプリの deploy ユーザ | push ごと | pull → schema 適用 → blue/green 入替 |

`converge` は冪等な収束操作。`yunirun` 自体が宣言的なので、NixOS の外に出ても
状態が追えなくならない。

## NixOS 以外のホストへ据え付ける

NixOS ではモジュールが unit とディレクトリと sudo の許可を宣言として持って
いる。それが無いホストでは `install` が同じものを置く。

```sh
# 何が置かれるかを見る
yunirun install --from ./config.json --dry-run

# 据え付ける (age 鍵が無ければ作る)
sudo yunirun install --from ./config.json --generate-keys
```

据え付ける前に前提を見て、足りないものをまとめて挙げる。何も置かずに止まる
ので、途中まで置かれた状態にはならない。

`--generate-keys` は設定が指す age 鍵が無ければ作る。既にあるものには触らない。
`age-keygen` に依存しなくなったので、新しいホストで鍵を用意する手段はこれになる。
**この鍵を失うと保存した秘密を復号できない。** `adminRecipient` に控えの宛先を
設定しておく。

`--root DIR` を付けると、その下に置くだけで systemd への反映は行わない。
イメージを組む際の staging に使える。

unit の `ExecStart` は実行した `yunirun` 自身を指す。消えうる場所 (`/tmp` など)
に居るまま据え付けようとすると断る。再起動後に起動しない unit ができるため。
移動したら `install` をやり直す。

NixOS では宣言と競合するので断る。そちらでは `services.yunirun` を使う。

置くのはここまでで、アプリを作るのは `converge` の仕事。deploy を許す認可
(opkssh など) は別に用意する必要がある。

**前提**: `podman` / `systemd` (logind 込み) / `sudo` / `visudo` /
`postgresql-client` / `pam_systemd.so` (Debian 系は `libpam-systemd`) と、
rootless podman に要る `uidmap`。`install` が据え付ける前に検査して、
足りないものをまとめて挙げる。

`pam_systemd.so` が要るのは、アプリが rootless の user unit として動くため。
無いと `XDG_RUNTIME_DIR` が設定されず `user@<uid>.service` が起動しない。
`converge` からは「systemd が起動しません」としか見えないので、先に検査する。

Debian 13 (systemd 257) で `install` から `converge` まで通してある。

| 確かめたこと | |
|---|---|
| アプリユーザ | 作成・`linger` 有効・`user@<uid>.service` が active |
| subuid/subgid | `yunirun-blog:4000000:65536` |
| rootless の unit | `blog-blue.container` / `blog-green.container` |
| HAProxy | active。backend 未配備なので frontend は 503 |
| DB | コンテナが active、`blog` (owner) と `blog_app` を作成 |
| 秘密 | 生成して age で暗号化し、`yunirun databases` で復号できる |

schema の適用は provision ではなく deploy 側にある。デプロイのたびに必要なため。

## 計測基盤を見る

すべて 127.0.0.1 にだけ bind してある。外から見るときは ssh のポート転送を使う。

```sh
ssh -N -L 8090:127.0.0.1:8090 yuniruyuni.net
# http://127.0.0.1:8090 を開く
```

Grafana には Prometheus と Loki が最初から繋いであり、板も 2 枚入っている。

| 板 | 中身 |
|---|---|
| **RED — アプリの応答** | 流量・失敗・所要時間をアプリごとに。出どころは HAProxy |
| **USE — ホストの資源** | CPU・メモリ・ディスク・ネットワークの使用率と飽和と誤り |

トレースは Tempo が受ける。版は 2.x の最新を使う。3.0 は compactor を
backendscheduler + backendworker に置き換えており、その worker が「走らせる
仕事が無い」たびにエラーを出す。単機で低負荷という使い方では常に空なので
鳴り続け、設定では消せない。2.10 系は現役で、3.0 系と同じ日に同じ Go 更新を
受けている。

アプリからは **Unix ソケット**で渡す。コンテナは
独立した netns に居てホストの loopback へ到達できないため、TCP では届かない。
DB と同じ方式。

ソケットには認証が無いので、繋げる相手を `yunirun-trace` グループで絞る
(DB のソケットは誰でも繋げるが、あちらは PostgreSQL がパスワードで認証する)。
ユーザ名前空間の中では補助グループがそのまま見えないので、アプリのコンテナには
`GroupAdd=keep-groups` を付ける。

アプリ側は環境変数だけで済む。

```
OTEL_EXPORTER_OTLP_ENDPOINT=unix:///run/tempo/otlp.sock
OTEL_EXPORTER_OTLP_INSECURE=true
OTEL_SERVICE_NAME=<app>
```

飽和には PSI (`/proc/pressure`) を使う。使用率に余裕があっても待たされている
ことがあり、平均だけでは掴めないため。

所要時間はパーセンタイルを出せない。exporter が持っているのは直近 1024 件の
平均と最大だけで、時間窓の分布ではない。健康確認は要求数に数えられない。

- **どの系が落ちているか**: `haproxy_server_status{state="UP"}`
- **応答数と失敗数 (RED の R と E)**: `haproxy_backend_http_responses_total`
- **応答時間 (D)**: `haproxy_backend_response_time_average_seconds`
- **ログ**: `{job="journal"}`。`container` でアプリごとに絞り込める
  (`{container="post-blue"}` など)

### アラート

`observability.alertWebhook` に送り先を書くと、次を見張って webhook を叩く。

| 規則 | 条件 |
|---|---|
| オリジンが落ちている | あるアプリの生きている系が 0 (2 分継続) |
| 片系だけで動いている | 複数系アプリの生きている系が 1 以下 (15 分継続。デプロイ中や singleton は鳴らさない) |
| 5xx を返している | 5xx の発生率が 0 より大きい (5 分継続) |
| 計測が届いていない | HAProxy の取り込みが失敗 (5 分継続。データが無い場合も鳴らす) |

条件は `haproxy_server_status{state="UP"} == 1` のように**絞ってはいけない**。
全系が落ちた瞬間に系列そのものが消え、閾値の比較対象が無くなって発火しない。
値をそのまま足して 0 と比べる。

送り先を webhook 1 つに寄せているのは、その先 (Discord なのかメールなのか) を
yunirun が知らずに済むようにするため。

外から HTTP を叩いても健全性の確認にはならない。Cloudflare の
`stale-while-revalidate` により、オリジンが完全に止まっていても 200 が返る
(実測で確認済み)。オリジンの生死はここで見る。

トレースは入れていない。OTLP を吐くアプリがまだ 1 つも無く、置いても空の
UI が増えるだけになる。計装したら Tempo を 1 つ足せば繋がる。
