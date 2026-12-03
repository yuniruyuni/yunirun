package render

import (
	"strings"
	"testing"

	"github.com/yuniruyuni/yunirun/internal/alloc"
	"github.com/yuniruyuni/yunirun/internal/manifest"
)

func sample() App {
	m, _ := manifest.Parse([]byte(`{}`))
	return App{
		Name:     "fighter",
		User:     "yunirun-fighter",
		Alloc:    alloc.Alloc{UID: 6000, Frontend: 8100, Blue: 8101, Green: 8102},
		Manifest: m,
		LocalTag: "localhost/fighter:current",
		DBName:   "fighter",
		DBUser:   "fighter_app",
		SockDir:  "/var/lib/yunirun-db/fighter/sock",
		EnvFile:  "/run/yunirun/fighter/runtime.env",
	}
}

func TestContainerUnitPublishesOnlyToLoopback(t *testing.T) {
	got := ContainerUnit(sample(), "blue")
	if !strings.Contains(got, "PublishPort=127.0.0.1:8101:3000") {
		t.Fatalf("loopback への publish になっていない:\n%s", got)
	}
	// 0.0.0.0 に開くと Cloudflare を迂回して直接叩けてしまう。
	if strings.Contains(got, "PublishPort=0.0.0.0") {
		t.Fatalf("外部に publish している:\n%s", got)
	}
}

func TestContainerUnitUsesUnixSocketForDatabase(t *testing.T) {
	got := ContainerUnit(sample(), "blue")
	if !strings.Contains(got, "Environment=PGHOST=/run/postgresql") {
		t.Fatalf("Unix ソケット経由になっていない:\n%s", got)
	}
	// TCP で繋ぐと、コンテナからホストの loopback 上の他サービスにも届く。
	if strings.Contains(got, "PGHOST=127.0.0.1") || strings.Contains(got, "PGHOST=localhost") {
		t.Fatalf("TCP で繋ごうとしている:\n%s", got)
	}
}

// 見せるのは自分専用 PostgreSQL のソケットだけ。共有ディレクトリを渡すと、
// パスワードを知っている相手が他アプリの DB へ繋げてしまう。
func TestContainerUnitMountsOnlyItsOwnSocketDirectory(t *testing.T) {
	got := ContainerUnit(sample(), "blue")
	if !strings.Contains(got, "Volume=/var/lib/yunirun-db/fighter/sock:/run/postgresql") {
		t.Fatalf("自分のソケットを見せていない:\n%s", got)
	}
	if strings.Contains(got, "Volume=/run/postgresql:/run/postgresql") {
		t.Fatalf("共有のソケットディレクトリを渡している:\n%s", got)
	}
}

// DB は到達経路を持たない。ネットワークを与えると、同じホスト上の他の
// コンテナから届きうる。
func TestDBUnitHasNoNetworkAndKeepsSecretsInAFile(t *testing.T) {
	got := DBUnit(sample(), DBSpec{
		Image:   "docker.io/library/postgres:18-alpine",
		DataDir: "/var/lib/yunirun-db/fighter/data",
		SockDir: "/var/lib/yunirun-db/fighter/sock",
		EnvFile: "/run/yunirun/fighter/db.env",
		Args:    []string{"-c", "shared_buffers=32MB"},
	})
	if !strings.Contains(got, "Network=none") {
		t.Fatalf("到達経路を持たせている:\n%s", got)
	}
	if strings.Contains(got, "PublishPort") {
		t.Fatalf("ポートを公開している:\n%s", got)
	}
	if !strings.Contains(got, "EnvironmentFile=/run/yunirun/fighter/db.env") {
		t.Fatalf("EnvironmentFile が無い:\n%s", got)
	}
	// unit ファイルは平文で置かれる。値が出てはいけない。
	if strings.Contains(got, "POSTGRES_PASSWORD=") {
		t.Fatalf("パスワードを直接埋め込んでいる:\n%s", got)
	}
}

func TestContainerUnitReferencesEnvFileWithoutEmbeddingValues(t *testing.T) {
	got := ContainerUnit(sample(), "blue")
	// unit にはパスしか現れない。値が出ると、unit を読める相手に秘密が渡る。
	if !strings.Contains(got, "EnvironmentFile=/run/yunirun/fighter/runtime.env") {
		t.Fatalf("EnvironmentFile が無い:\n%s", got)
	}
	if strings.Contains(got, "DB_PASSWORD=") {
		t.Fatalf("値を直接埋め込んでいる:\n%s", got)
	}
}

func TestContainerUnitOmitsDatabaseWhenUnused(t *testing.T) {
	a := sample()
	a.DBName, a.DBUser = "", ""
	got := ContainerUnit(a, "blue")
	if strings.Contains(got, "postgresql") || strings.Contains(got, "DB_USER") {
		t.Fatalf("DB を使わないのに DB 設定が出ている:\n%s", got)
	}
}

func TestContainerUnitIncludesDeclaredEnv(t *testing.T) {
	a := sample()
	m, _ := manifest.Parse([]byte(`{"app":{"env":{"APP_URL":"https://x.example","B":"2"}}}`))
	a.Manifest = m
	got := ContainerUnit(a, "blue")
	if !strings.Contains(got, "Environment=APP_URL=https://x.example") {
		t.Fatalf("宣言した env が出ていない:\n%s", got)
	}
}

// 秘密は EnvironmentFile 経由で渡す。unit に値が出ると、unit を読める相手に
// 秘密が渡る。
//
// マニフェストに書けるのは秘密でない env だけなので、unit を作る側は秘密を
// 受け取りようがない。ここで見るのは、その受け口が実際に張られていること。
func TestContainerUnitKeepsSecretsOutOfTheUnitFile(t *testing.T) {
	a := sample()
	m, err := manifest.Parse([]byte(`{"app":{"env":{"PUBLIC_URL":"https://x.example"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	a.Manifest = m
	got := ContainerUnit(a, "blue")
	if !strings.Contains(got, "EnvironmentFile=") {
		t.Fatalf("秘密の受け口が無い:\n%s", got)
	}
	// unit に現れてよいのは宣言した秘密でない env だけ。
	for _, line := range strings.Split(got, "\n") {
		v, ok := strings.CutPrefix(strings.TrimSpace(line), "Environment=")
		if !ok {
			continue
		}
		name, _, _ := strings.Cut(v, "=")
		switch name {
		case "PUBLIC_URL", "PORT", "PGHOST", "PGPORT", "DB_USER", "DB_NAME",
			"DB_APP_NAME", "OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_PROTOCOL",
			"OTEL_EXPORTER_OTLP_INSECURE", "OTEL_SERVICE_NAME", "OTEL_TRACES_EXPORTER":
		default:
			t.Errorf("宣言していない値が unit に出ている: %s", line)
		}
	}
}

func TestContainerUnitIsStableAcrossRuns(t *testing.T) {
	// 生成が非決定的だと、内容が同じでも converge のたびに unit が書き換わり
	// 無用な再起動を招く。map の反復順に引きずられないことを確かめる。
	a := sample()
	// 反復順に引きずられないことを確かめるため、複数の env を入れる。
	m, _ := manifest.Parse([]byte(`{"app":{"env":{"C":"3","A":"1","B":"2"}}}`))
	a.Manifest = m
	first := ContainerUnit(a, "blue")
	for i := 0; i < 20; i++ {
		if ContainerUnit(a, "blue") != first {
			t.Fatal("生成結果が実行ごとに変わる")
		}
	}
}

func TestHAProxySendsHostHeaderOnHealthCheck(t *testing.T) {
	got := HAProxy([]App{sample()})
	// Host を送らないと、Host で振り分けるアプリが 404 を返して DOWN のままになる。
	if !strings.Contains(got, "http-check send meth GET uri /health ver HTTP/1.1 hdr Host localhost") {
		t.Fatalf("Host ヘッダを送っていない:\n%s", got)
	}
}

func TestHAProxyOrdersAppsDeterministically(t *testing.T) {
	a, b := sample(), sample()
	b.Name = "costume"
	x := HAProxy([]App{a, b})
	y := HAProxy([]App{b, a})
	if x != y {
		t.Fatal("入力順で設定が変わる")
	}
	if strings.Index(x, "frontend costume") > strings.Index(x, "frontend fighter") {
		t.Fatal("名前順になっていない")
	}
}

// 同名にすると haproxy 3.3 で動かなくなる。
func TestHAProxyGivesFrontendAndBackendDistinctNames(t *testing.T) {
	got := HAProxy([]App{sample()})
	if !strings.Contains(got, "frontend fighter_in") || !strings.Contains(got, "backend fighter_out") {
		t.Fatalf("名前が分かれていない:\n%s", got)
	}
	if strings.Contains(got, "frontend fighter\n") {
		t.Fatalf("frontend が backend と同名:\n%s", got)
	}
}

func TestWorkloadUnitIsOneshotNotRestarting(t *testing.T) {
	got := WorkloadUnit(sample(), "cleanup", WorkloadSpec{Image: "x", DBUser: "fighter_app"})
	if !strings.Contains(got, "Type=oneshot") {
		t.Fatalf("oneshot になっていない:\n%s", got)
	}
	// 一度だけ走るものを Restart=always にすると回り続ける。
	if strings.Contains(got, "Restart=always") {
		t.Fatalf("再起動し続ける設定になっている:\n%s", got)
	}
}

func TestWorkloadUnitUsesGivenRoleNotAlwaysOwner(t *testing.T) {
	got := WorkloadUnit(sample(), "cleanup", WorkloadSpec{Image: "x", DBUser: "fighter_app"})
	// cleanup が owner で繋ぐと、日次で動くものに DDL 権限が付く。
	if !strings.Contains(got, "Environment=DB_USER=fighter_app") {
		t.Fatalf("app ロールで繋いでいない:\n%s", got)
	}
}

func TestTimerUnitSchedulesAndCatchesUp(t *testing.T) {
	got := TimerUnit(sample(), "cleanup", WorkloadSpec{Schedule: "*-*-* 02:23:00"})
	if !strings.Contains(got, "OnCalendar=*-*-* 02:23:00") {
		t.Fatalf("スケジュールが入っていない:\n%s", got)
	}
	// 停止中に時刻を過ぎた分を落とさない。
	if !strings.Contains(got, "Persistent=true") {
		t.Fatalf("Persistent が無い:\n%s", got)
	}
}

// listener が 1 つも無いと haproxy は "no listener" で exit(2) する。
// アプリを一時的に全部外したときに haproxy が落ちたままにならないようにする。
func TestHAProxyStillHasAListenerWithNoApps(t *testing.T) {
	got := HAProxy(nil)
	if !strings.Contains(got, "frontend yunirun_placeholder") {
		t.Fatalf("待機用 listener が無い:\n%s", got)
	}
	if !strings.Contains(got, "bind 127.0.0.1:8099") {
		t.Fatalf("bind が無い:\n%s", got)
	}
}

func TestHAProxyPlaceholderDisappearsOnceAppsExist(t *testing.T) {
	got := HAProxy([]App{sample()})
	// アプリがあるのに待機用が残ると、余計なポートを占有し続ける。
	if strings.Contains(got, "yunirun_placeholder") {
		t.Fatalf("待機用 listener が残っている:\n%s", got)
	}
}

// ワークロードの多くはアプリ本体と同じバイナリを別の入口で動かすもので、
// 保持期間やバッチ幅といった設定を本体と共有する。渡さないと既定値で動き、
// しかも黙って動くので気付けない。
func TestWorkloadUnitCarriesTheAppEnvironment(t *testing.T) {
	a := App{
		Name:   "fighter",
		DBName: "fighter",
		Manifest: &manifest.Manifest{App: manifest.App{
			Env: map[string]string{
				"SHARE_RETENTION_DAYS": "30",
				"PGUSER":               "fighter_app",
			},
		}},
	}
	out := WorkloadUnit(a, "cleanup", WorkloadSpec{
		Image: "localhost/fighter:current", DBUser: "fighter_app",
	})
	for _, want := range []string{
		"Environment=PGUSER=fighter_app",
		"Environment=SHARE_RETENTION_DAYS=30",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("%q が無い:\n%s", want, out)
		}
	}
}

// 秘密は unit ファイルに現れてはいけない。unit は平文で置かれる。
//
// 秘密は EnvironmentFile= の先へ入る。宣言できるのは秘密でない env だけで、
// そちらは unit に出てよい。
func TestWorkloadUnitKeepsSecretsInTheEnvFile(t *testing.T) {
	a := App{
		Name:   "fighter",
		DBName: "fighter",
		Manifest: &manifest.Manifest{App: manifest.App{
			Env: map[string]string{"PUBLIC_URL": "https://fighter.example"},
		}},
	}
	out := WorkloadUnit(a, "cleanup", WorkloadSpec{
		Image: "x", DBUser: "fighter_app", EnvFile: "/run/yunirun/fighter/runtime.env",
	})
	// 秘密の入り口はこれだけ。無いと秘密を渡す手段が unit しか無くなる。
	if !strings.Contains(out, "EnvironmentFile=/run/yunirun/fighter/runtime.env") {
		t.Fatalf("EnvironmentFile が無い:\n%s", out)
	}
	if !strings.Contains(out, "Environment=PUBLIC_URL=https://fighter.example") {
		t.Fatalf("秘密でない env が unit に出ていない:\n%s", out)
	}
}

// 同じバイナリでも入口が違えば適切な値が違う。fighter の cleanup は接続
// プールを 1 に絞り、文が長いので statement timeout を伸ばす。
func TestWorkloadEnvOverridesTheAppEnv(t *testing.T) {
	a := App{
		Name:   "fighter",
		DBName: "fighter",
		Manifest: &manifest.Manifest{App: manifest.App{
			Env: map[string]string{"PGPOOL_MAX": "5", "SHARE_RETENTION_DAYS": "30"},
		}},
	}
	out := WorkloadUnit(a, "cleanup", WorkloadSpec{
		Image: "x", DBUser: "fighter_app",
		Env: map[string]string{"PGPOOL_MAX": "1", "CLEANUP_BATCH_SIZE": "500"},
	})
	// systemd は同じ名前が複数あれば後のものを採る。順序が逆になっていないか。
	app := strings.Index(out, "Environment=PGPOOL_MAX=5")
	own := strings.Index(out, "Environment=PGPOOL_MAX=1")
	if app < 0 || own < 0 {
		t.Fatalf("両方の宣言が要る:\n%s", out)
	}
	if own < app {
		t.Fatalf("ワークロード固有の値が先に来ている。上書きにならない:\n%s", out)
	}
	for _, want := range []string{
		"Environment=SHARE_RETENTION_DAYS=30",
		"Environment=CLEANUP_BATCH_SIZE=500",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("%q が無い:\n%s", want, out)
		}
	}
}

// Quadlet の Exec はコマンドライン全体を 1 行で書く。引数ごとに 1 行に
// すると最後の行だけが効き、残りが落ちる。引数が 1 つのうちは偶然動くので
// 気付きにくい。実際 postgres が
//
//	invalid argument: "autovacuum_max_workers=1"
//
// で起動できなかった。
func TestExecIsOneLineForTheWholeCommand(t *testing.T) {
	a := App{Name: "fighter", Manifest: &manifest.Manifest{}}
	for _, got := range []string{
		WorkloadUnit(a, "cleanup", WorkloadSpec{
			Image: "x", Args: []string{"--batch=cleanup", "--verbose"},
		}),
		DBUnit(a, DBSpec{
			Image: "x", Args: []string{"-c", "shared_buffers=32MB", "-c", "max_connections=20"},
		}),
	} {
		n := strings.Count(got, "\nExec=")
		if n != 1 {
			t.Fatalf("Exec が %d 行ある。1 行でなければ引数が落ちる:\n%s", n, got)
		}
	}
	if !strings.Contains(DBUnit(a, DBSpec{Image: "x",
		Args: []string{"-c", "shared_buffers=32MB"}}), "Exec=-c shared_buffers=32MB") {
		t.Fatal("引数が繋がっていない")
	}
}

// 公式 image は /var/lib/postgresql が postgres 所有である前提で書かれて
// いる。root 所有のディレクトリを bind mount すると、権限を落とした後の
// mkdir が Permission denied で落ちる。
func TestDBUnitLetsPodmanFixTheMountOwnership(t *testing.T) {
	got := DBUnit(App{Name: "fighter", Manifest: &manifest.Manifest{}}, DBSpec{
		Image: "x", DataDir: "/d", SockDir: "/s", EnvFile: "/e",
	})
	if !strings.Contains(got, "User=postgres") {
		t.Fatalf("実行ユーザを指定していない:\n%s", got)
	}
	for _, want := range []string{"Volume=/d:/var/lib/postgresql:U", "Volume=/s:/var/run/postgresql:U"} {
		if !strings.Contains(got, want) {
			t.Fatalf("%q が無い。所有者が合わず起動できない:\n%s", want, got)
		}
	}
}

// pg_isready は既定で postgres を名乗る。この構成では superuser の名前が
// アプリごとに違うので、存在しないロールへの接続が毎回 FATAL としてログに
// 残り、健康確認の transient unit も失敗扱いになる。
func TestDBUnitHealthCheckUsesTheOwnerRole(t *testing.T) {
	got := DBUnit(App{Name: "fighter", Manifest: &manifest.Manifest{}}, DBSpec{
		Image: "x", Owner: "fighter",
	})
	if !strings.Contains(got, "HealthCmd=pg_isready -q -U fighter") {
		t.Fatalf("所有ロールを渡していない:\n%s", got)
	}
}

// 計測の口は常に出す。アプリが 0 個でも、HAProxy 自体の状態は見たい。
func TestHAProxyAlwaysExposesMetrics(t *testing.T) {
	for _, apps := range [][]App{nil, {{Name: "a", Manifest: &manifest.Manifest{}}}} {
		got := HAProxy(apps)
		if !strings.Contains(got, "prometheus-exporter") {
			t.Fatalf("計測の口が無い (apps=%d):\n%s", len(apps), got)
		}
	}
}

// コンテナの中には /dev/log が無い。そこを指すとログが黙って消える。
func TestHAProxyLogsToStdoutBecauseThereIsNoDevLogInAContainer(t *testing.T) {
	got := HAProxy(nil)
	if strings.Contains(got, "/dev/log") {
		t.Fatalf("コンテナに無い /dev/log を指している:\n%s", got)
	}
	if !strings.Contains(got, "log stdout") {
		t.Fatalf("標準出力へ出していない:\n%s", got)
	}
}

// 経路ごと落とすと、どこへ届いたのかが全く分からなくなる。要求ログを
// 持たないアプリ (costume / lom / web) では、ここが唯一の情報源になる。
//
// URL に秘密を載せない方針にしたので、伏せる仕組みは持たない。載せられない
// 値はフラグメントへ置く (サーバへ送信されないので、どの記録にも現れない)。
func TestHAProxyLogsWhereTheRequestLanded(t *testing.T) {
	got := HAProxy(nil)
	if !strings.Contains(got, "option httplog") {
		t.Fatalf("要求を記録していない:\n%s", got)
	}
	// 伏せる仕組みの残骸が無いこと。あると、守っているつもりで守っていない
	// 場所ができる。
	for _, gone := range []string{"regsub", "txn.path", "log-format"} {
		if strings.Contains(got, gone) {
			t.Errorf("廃止した仕組みが残っている: %s", gone)
		}
	}
}

// -db が無いとコンテナが即座に終了し、-W が無いと USR2 で読み直せない。
func TestHAProxyUnitRunsInForegroundWithAMaster(t *testing.T) {
	got := HAProxyUnit("example/haproxy:1", "/etc/yunirun/haproxy.cfg")
	if !strings.Contains(got, "Exec=haproxy -W -db -f /etc/yunirun/haproxy.cfg") {
		t.Fatalf("起動指定が違う:\n%s", got)
	}
	// 設定を読めないと起動できない。読み取り専用で渡す。
	if !strings.Contains(got, "Volume=/etc/yunirun/haproxy.cfg:/etc/yunirun/haproxy.cfg:ro") {
		t.Fatalf("設定が渡っていない:\n%s", got)
	}
	// 127.0.0.1 の frontend を開き、同じ 127.0.0.1 のアプリへ繋ぐ。
	if !strings.Contains(got, "Network=host") {
		t.Fatalf("ホストのネットワークを使っていない:\n%s", got)
	}
}

// 宣言していないアプリの unit は 1 バイトも変えない。変わると converge の
// たびではなく、この変更を入れた最初の収束で全アプリが再起動する。
func TestContainerUnitOmitsDataWhenUndeclared(t *testing.T) {
	got := ContainerUnit(sample(), "blue")
	if strings.Contains(got, ":/data") || strings.Contains(got, "DATA_DIR") {
		t.Fatalf("宣言していないのに永続領域を渡している:\n%s", got)
	}
}

// 入れ替えでファイルを失わないよう、blue と green が同じ場所を見る。
func TestBothColorsMountTheSameDataDirectory(t *testing.T) {
	a := sample()
	a.DataDir = "/var/lib/yunirun-data/fighter"
	for _, c := range Colors {
		got := ContainerUnit(a, c)
		for _, want := range []string{
			"Volume=/var/lib/yunirun-data/fighter:/data\n",
			"Environment=DATA_DIR=/data\n",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("%s に %q が無い:\n%s", c, want, got)
			}
		}
	}
}

// :U を付けると podman が起動のたびに中身を再帰的に chown する。ファイルが
// 溜まるほど起動が遅くなり、入れ替えのたびに 2 回走る。読み取り専用にも
// しない (アップロードを受ける場所なので)。
func TestDataVolumeIsWritableAndNotChownedOnEveryStart(t *testing.T) {
	a := sample()
	a.DataDir = "/var/lib/yunirun-data/fighter"
	got := ContainerUnit(a, "blue")
	for _, line := range strings.Split(got, "\n") {
		if !strings.HasPrefix(line, "Volume=/var/lib/yunirun-data/") {
			continue
		}
		if line != "Volume=/var/lib/yunirun-data/fighter:/data" {
			t.Fatalf("マウントに余計な指定が付いている: %s", line)
		}
	}
}

// 宣言で足されるのはマウントと DATA_DIR の 2 行だけ。他の行が動くと、
// 宣言の有無で関係の無い挙動まで変わる。
func TestDataAddsOnlyTheMountAndItsLocation(t *testing.T) {
	without := ContainerUnit(sample(), "green")
	a := sample()
	a.DataDir = "/var/lib/yunirun-data/fighter"
	with := ContainerUnit(a, "green")
	stripped := strings.Replace(with,
		"Volume=/var/lib/yunirun-data/fighter:/data\nEnvironment=DATA_DIR=/data\n", "", 1)
	if stripped != without {
		t.Fatalf("2 行以外も変わっている:\n--- 宣言なし\n%s\n--- 宣言あり\n%s", without, with)
	}
}

// アプリ側が DATA_DIR を書いていても、実際のマウント先が勝つ。systemd は
// 同じ名前なら後のものを採る。
func TestDataDirOverridesTheAppEnv(t *testing.T) {
	a := sample()
	a.DataDir = "/var/lib/yunirun-data/fighter"
	m, _ := manifest.Parse([]byte(`{"app":{"env":{"DATA_DIR":"/elsewhere"}}}`))
	a.Manifest = m
	got := ContainerUnit(a, "blue")
	if strings.LastIndex(got, "DATA_DIR=/data") < strings.LastIndex(got, "DATA_DIR=/elsewhere") {
		t.Fatalf("アプリの値が後に来ている:\n%s", got)
	}
}

// 定期実行の片付けも同じ場所を見る。
func TestWorkloadUnitMountsTheDataDirectory(t *testing.T) {
	a := sample()
	a.DataDir = "/var/lib/yunirun-data/fighter"
	got := WorkloadUnit(a, "cleanup", WorkloadSpec{Image: "x", DBUser: "fighter_app"})
	if !strings.Contains(got, "Volume=/var/lib/yunirun-data/fighter:/data\n") ||
		!strings.Contains(got, "Environment=DATA_DIR=/data\n") {
		t.Fatalf("永続領域を渡していない:\n%s", got)
	}
	if strings.Contains(WorkloadUnit(sample(), "cleanup", WorkloadSpec{Image: "x"}), "DATA_DIR") {
		t.Fatal("宣言していないのに渡している")
	}
}
