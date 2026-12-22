package render

// 計測基盤。yunirun が管理する付帯コンテナとして立てる。
//
// アプリと違ってリポジトリから deploy されるものではないので、HAProxy と
// 同じく converge が unit と設定の両方を生成する。
//
// ログ (Loki) とトレース (Tempo) は yuniview に移行したため廃止した。
// 収集 (Alloy) も Loki への転送だけだったので同時に廃止した。
// 残るのは Prometheus (メトリクス)・Grafana (可視化・アラート)・
// node exporter (ホスト資源)。

import (
	"fmt"
	"path/filepath"
	"strings"
)

// 付帯コンテナが使うポート。アプリの割り当て帯 (basePort 以降) の外に取る。
const (
	GrafanaPort    = 8090
	PrometheusPort = 8091
	NodePort       = 8094
	UsagePort      = 8096
)

// StackSpec は計測基盤を組み立てるのに要るもの。
type StackSpec struct {
	// Dir はデータの置き場所。中に各コンポーネントのディレクトリを作る。
	Dir string
	// ConfDir は生成した設定の置き場所。
	ConfDir string

	PrometheusImage string
	GrafanaImage    string
	NodeImage       string

	// Retention はメトリクスの保持期間。
	Retention string

	// AlertWebhook はアラートの送り先。空なら送り先を作らない
	// (規則は入るので Grafana の画面では発火が見える)。
	AlertWebhook string
}

// データソースの uid は固定する。アラート規則がここを名前で指すので、
// Grafana に自動採番させると規則側から参照できない。
const (
	PrometheusUID = "yunirun-prometheus"
)

// PrometheusConfig は取り込み対象を書き出す。
//
// 対象は HAProxy の exporter だけでよい。HAProxy は全アプリの経路を担って
// いるので、そこに全アプリの Rate・Errors・Duration が揃っている。
// アプリ側に計装を足す必要が無いのが利点。
func (s StackSpec) PrometheusConfig() string {
	var b strings.Builder
	p := func(f string, v ...any) { fmt.Fprintf(&b, f+"\n", v...) }
	p("global:")
	p("  scrape_interval: 15s")
	p("scrape_configs:")
	p("  - job_name: haproxy")
	p("    static_configs:")
	p("      - targets: ['127.0.0.1:%d']", MetricsPort)
	// アプリごとの資源。ホスト全体では「どのアプリが食っているか」が
	// 分からない。cgroup を読むだけなので追加のコンテナは要らない。
	p("  - job_name: units")
	p("    static_configs:")
	p("      - targets: ['127.0.0.1:%d']", UsagePort)
	// ホストの資源。USE (使用率・飽和・誤り) はここからしか取れない。
	p("  - job_name: node")
	p("    static_configs:")
	p("      - targets: ['127.0.0.1:%d']", NodePort)
	// 自分自身も見る。取り込みが止まっていることに気付けるようにする。
	p("  - job_name: prometheus")
	p("    static_configs:")
	p("      - targets: ['127.0.0.1:%d']", PrometheusPort)
	return b.String()
}

// GrafanaDatasources は接続先を書き出す。
//
// 手で足させない。UI で足したものは Grafana の DB にしか残らず、作り直すと
// 消える。
func (s StackSpec) GrafanaDatasources() string {
	var b strings.Builder
	p := func(f string, v ...any) { fmt.Fprintf(&b, f+"\n", v...) }
	p("apiVersion: 1")
	// 先に同名のものを消す。uid を後から固定したとき、既に別の uid で
	// 登録されていると Grafana が
	//   Datasource provisioning error: data source not found
	// で起動そのものに失敗する。消してから入れ直せばこの経路を通らない。
	// uid は固定してあるので、入れ直しても参照は切れない。
	p("deleteDatasources:")
	p("  - name: Prometheus")
	p("    orgId: 1")
	// Loki と Tempo は yuniview に移行済み。残っていれば消す。
	p("  - name: Loki")
	p("    orgId: 1")
	p("  - name: Tempo")
	p("    orgId: 1")
	p("datasources:")
	p("  - name: Prometheus")
	p("    uid: %s", PrometheusUID)
	p("    type: prometheus")
	p("    access: proxy")
	p("    url: http://127.0.0.1:%d", PrometheusPort)
	p("    isDefault: true")
	return b.String()
}

// stackUnit は付帯コンテナ 1 つ分の Quadlet unit を組み立てる。
//
// どれも Network=host にする。互いに 127.0.0.1 で繋ぎ、HAProxy の exporter も
// 127.0.0.1 にあるため。外へは開かない (各プロセスに 127.0.0.1 を bind させる)。
func stackUnit(name, desc, image string, opts []string) string {
	var b strings.Builder
	p := func(f string, v ...any) { fmt.Fprintf(&b, f+"\n", v...) }
	p("[Unit]")
	p("Description=yunirun: %s", desc)
	p("")
	p("[Container]")
	p("ContainerName=%s", name)
	p("Image=%s", image)
	p("Network=host")
	for _, o := range opts {
		p("%s", o)
	}
	p("")
	p("[Service]")
	p("Restart=always")
	p("RestartSec=10")
	p("")
	p("[Install]")
	p("WantedBy=multi-user.target")
	return b.String()
}

// StackUnits は付帯コンテナの unit を名前つきで返す。
//
// 中身が書けないと起動しないので、呼ぶ側は設定を先に置くこと。
func (s StackSpec) StackUnits() map[string]string {
	// 送り先が無いときは mount しない。無いファイルを指すと Quadlet が
	// RequiresMountsFor でその unit ごと起動できなくなる。
	grafana := []string{
		fmt.Sprintf("Volume=%s/grafana-datasources.yaml:/etc/grafana/provisioning/datasources/yunirun.yaml:ro", s.ConfDir),
		fmt.Sprintf("Volume=%s/grafana-alerting.yaml:/etc/grafana/provisioning/alerting/rules.yaml:ro", s.ConfDir),
		fmt.Sprintf("Volume=%s/grafana-dashboards.yaml:/etc/grafana/provisioning/dashboards/yunirun.yaml:ro", s.ConfDir),
		fmt.Sprintf("Volume=%s/dashboards:/etc/grafana/provisioning/dashboards/yunirun:ro", s.ConfDir),
	}
	if s.AlertWebhook != "" {
		grafana = append(grafana,
			fmt.Sprintf("Volume=%s/grafana-contactpoints.yaml:/etc/grafana/provisioning/alerting/contactpoints.yaml:ro", s.ConfDir))
	}
	grafana = append(grafana,
		fmt.Sprintf("Volume=%s/grafana:/var/lib/grafana:U", s.Dir),
		// 127.0.0.1 にだけ bind する。外からは ssh のポート転送で見る。
		"Environment=GF_SERVER_HTTP_ADDR=127.0.0.1",
		fmt.Sprintf("Environment=GF_SERVER_HTTP_PORT=%d", GrafanaPort),
		// 到達できる時点でホストに入れているので、そこで改めて
		// 認証させる意味が無い。認証を足すのは外へ開くときに。
		"Environment=GF_AUTH_ANONYMOUS_ENABLED=true",
		"Environment=GF_AUTH_ANONYMOUS_ORG_ROLE=Admin",
		"Environment=GF_AUTH_BASIC_ENABLED=false",
		// 外へ送らない。
		"Environment=GF_ANALYTICS_REPORTING_ENABLED=false",
		"Environment=GF_ANALYTICS_CHECK_FOR_UPDATES=false",
	)

	// :U を付けるのは、bind mount の元が root 所有で、各 image が別々の
	// 非 root ユーザで動くため。付けないと書き込みが Permission denied になる。
	return map[string]string{
		"yunirun-prometheus.container": stackUnit(
			"yunirun-prometheus", "Prometheus", s.PrometheusImage, []string{
				fmt.Sprintf("Volume=%s/prometheus.yml:/etc/prometheus/prometheus.yml:ro", s.ConfDir),
				fmt.Sprintf("Volume=%s/prometheus:/prometheus:U", s.Dir),
				fmt.Sprintf("Exec=--config.file=/etc/prometheus/prometheus.yml --storage.tsdb.path=/prometheus --storage.tsdb.retention.time=%s --web.listen-address=127.0.0.1:%d", s.Retention, PrometheusPort),
			}),

		"yunirun-node.container": stackUnit(
			"yunirun-node", "node exporter (ホストの資源)", s.NodeImage, []string{
				// ホスト側の /proc /sys /  を見せる。これが無いとコンテナ自身の
				// 資源を報告してしまい、ホストの使用率にならない。
				"Volume=/proc:/host/proc:ro",
				"Volume=/sys:/host/sys:ro",
				"Volume=/:/host/root:ro,rslave",
				// 収束の外にある仕組みが置いた指標を取り込む。
				fmt.Sprintf("Volume=%s:/host/textfile:ro", s.TextfileDir()),
				fmt.Sprintf("Exec=--path.procfs=/host/proc --path.sysfs=/host/sys --path.rootfs=/host/root --collector.textfile.directory=/host/textfile --web.listen-address=127.0.0.1:%d", NodePort),
			}),

		"yunirun-grafana.container": stackUnit(
			"yunirun-grafana", "Grafana", s.GrafanaImage, grafana),
	}
}

// StackDataDirs は unit へ渡すために作っておく必要がある場所を返す。
//
// unit の Volume とこの一覧がずれると、podman が
// "statfs ...: no such file or directory" で起動できない (実際に踏んだ)。
// 一覧を 1 か所に置いて、両方がここを見るようにする。
// TextfileDir は node exporter が取り込む指標ファイルの置き場所を返す。
//
// 収束の外にある仕組み (バックアップなど) が「最後に成功した時刻」のような
// 事実をここへ置くと、その場で指標になる。yunirun 側は場所と取り込みだけを
// 用意し、中身が何かは知らない。
func (s StackSpec) TextfileDir() string {
	return filepath.Join(s.Dir, "textfile")
}

func (s StackSpec) StackDataDirs() []string {
	out := []string{s.TextfileDir()}
	for _, d := range []string{"prometheus", "grafana"} {
		out = append(out, filepath.Join(s.Dir, d))
	}
	return out
}

// StackInputs は unit ごとに「中身が変わったら入れ直すべきファイル」を返す。
//
// unit の内容が同じでも、渡している設定が変われば動いているものは古い。
// HAProxy はここに含めない。あちらは USR2 で読み直せるので、入れ直すより
// 繋ぎっぱなしの接続を保つ方がよい。
func (s StackSpec) StackInputs(confDir string) map[string][]string {
	j := func(n string) string { return filepath.Join(confDir, n) }
	return map[string][]string{
		"yunirun-prometheus.container": {j("prometheus.yml")},
		"yunirun-node.container":       nil,
		"yunirun-grafana.container": {
			j("grafana-datasources.yaml"), j("grafana-alerting.yaml"),
			j("grafana-contactpoints.yaml"), j("grafana-dashboards.yaml"),
			// 板は Grafana が 30 秒ごとに読み直すので、入れ直さなくてよい。
		},
	}
}

// StackDashboards はダッシュボードを名前つきで返す。
//
// 設定ファイルとは別に返すのは、Grafana が「ダッシュボードだけが入った
// ディレクトリ」を見に行く作りだから。設定ファイルと同じ場所に置くと、
// 設定ファイルまでダッシュボードとして読もうとして失敗する。
func (s StackSpec) StackDashboards() map[string]string {
	return map[string]string{
		"red.json": REDDashboard(),
		"use.json": USEDashboard(),
	}
}

// GrafanaDashboardProvider はダッシュボードの置き場所を教える設定。
func (s StackSpec) GrafanaDashboardProvider() string {
	var b strings.Builder
	p := func(f string, v ...any) { fmt.Fprintf(&b, f+"\n", v...) }
	p("apiVersion: 1")
	p("providers:")
	p("  - name: yunirun")
	p("    orgId: 1")
	p("    folder: yunirun")
	p("    type: file")
	// UI で編集させない。宣言から作っているので、編集しても次の収束で戻る。
	p("    allowUiUpdates: false")
	p("    disableDeletion: false")
	p("    updateIntervalSeconds: 30")
	p("    options:")
	p("      path: /etc/grafana/provisioning/dashboards/yunirun")
	p("      foldersFromFilesStructure: false")
	return b.String()
}

// StackFiles は生成する設定ファイルを名前つきで返す。
func (s StackSpec) StackFiles() map[string]string {
	out := map[string]string{
		"prometheus.yml":           s.PrometheusConfig(),
		"grafana-datasources.yaml": s.GrafanaDatasources(),
		"grafana-alerting.yaml":    s.GrafanaAlerting(),
		"grafana-dashboards.yaml":  s.GrafanaDashboardProvider(),
	}
	// 送り先が無いときは書かない。空の url を入れると Grafana が起動時に
	// 設定の取り込みごと失敗する。
	if s.AlertWebhook != "" {
		out["grafana-contactpoints.yaml"] = s.GrafanaContactPoints()
	}
	return out
}

// alertRule はアラート 1 件分。
type alertRule struct {
	UID, Title, Expr, Op, Threshold, For, Severity, Summary, NoData string
}

// alertRules は見張る内容。
//
// どれも「値をそのまま足す」形で書く。haproxy_server_status{state="UP"} == 1 と
// 絞ると、全系が落ちたときに系列そのものが消えて閾値の比較対象が無くなり、
// 最も必要な瞬間に発火しない。実機で確認した (絞ると template_out が消え、
// 絞らなければ 0 が残った)。
func alertRules() []alertRule {
	return []alertRule{
		{
			UID: "yunirun-origin-down", Title: "オリジンが落ちている",
			Expr: `sum by (proxy) (haproxy_server_status{state="UP"})`,
			Op:   "lt", Threshold: "1", For: "2m", Severity: "critical",
			Summary: "{{ $labels.proxy }} は生きている系が 1 つも無い",
			NoData:  "NoData",
		},
		{
			UID: "yunirun-replica-down", Title: "片系だけで動いている",
			// singleton (構成上の系が 1 本だけ) は最初から 1 が正常なので対象外にする。
			// state="UP" は 0/1 のゲージなので、全系が落ちていても count は構成上の本数を返す。
			Expr: `sum by (proxy) (haproxy_server_status{state="UP"}) and count by (proxy) (haproxy_server_status{state="UP"}) > 1`,
			// デプロイ中は片系が入れ替わるので、そこでは鳴らさない。
			Op: "lt", Threshold: "2", For: "15m", Severity: "warning",
			Summary: "{{ $labels.proxy }} は片系だけで動いている",
			NoData:  "NoData",
		},
		{
			UID: "yunirun-backend-errors", Title: "5xx を返している",
			Expr: `sum by (proxy) (rate(haproxy_backend_http_responses_total{code="5xx"}[5m]))`,
			Op:   "gt", Threshold: "0", For: "5m", Severity: "warning",
			Summary: "{{ $labels.proxy }} が 5xx を返している",
			NoData:  "NoData",
		},
		{
			UID: "yunirun-disk-low", Title: "ディスクが少ない",
			// 装置でまとめる。同じ装置を複数の場所へ結び付けている場合
			// (NixOS の /nix/store など) に、同じ 1 台で二重に鳴るのを避ける。
			// 仮想のファイルシステムは実体が無いので外す。
			Expr: `min by (device) (` +
				`node_filesystem_avail_bytes{fstype!~"tmpfs|ramfs|overlay|squashfs|fuse.*"} / ` +
				`node_filesystem_size_bytes{fstype!~"tmpfs|ramfs|overlay|squashfs|fuse.*"} * 100)`,
			// 埋まってから気づいても遅い。片付ける時間が要るので早めに鳴らす。
			Op: "lt", Threshold: "15", For: "15m", Severity: "warning",
			Summary: "{{ $labels.device }} の空きが 15% を切っている",
			NoData:  "NoData",
		},
		{
			UID: "yunirun-converge-failed", Title: "共有処理またはアプリの収束失敗",
			Expr: `max by (scope, app) (yunirun_converge_failed{job="units"})`,
			Op:   "gt", Threshold: "0", For: "2m", Severity: "critical",
			Summary: "収束失敗: {{ $labels.scope }} / {{ $labels.app }}",
			NoData:  "Alerting",
		},
		{
			UID: "yunirun-backup-stale", Title: "バックアップが取れていない",
			// 「失敗した」ではなく「成功していない」を見る。失敗を見ると、
			// そもそも動かなかった場合を取りこぼす。timer が止まっていても
			// script が消えていても、成功が途絶えれば同じように現れる。
			//
			// まとめる名前に job は使えない。Prometheus は取り込み側の
			// ジョブ名で job を上書きするので (指標側の値は exported_job へ
			// 追いやられる)、全部のバックアップが 1 系列に潰れる。そうなると
			// 1 つが止まっても他の成功が max で拾われて隠れる。実機で
			// job="postgresql" が job="node" に化けることを確認した。
			Expr: `time() - max by (backup) (yunirun_backup_last_success_seconds)`,
			// 1 日 1 回の想定に対して 36 時間。1 回の失敗では鳴らさず、
			// 2 回続けて取れていない状態を捉える。
			Op: "gt", Threshold: "129600", For: "10m", Severity: "critical",
			Summary: "{{ $labels.backup }} のバックアップが 36 時間以上成功していない",
			// 指標そのものが消えるのも「取れていない」の一種。黙らせない。
			NoData: "Alerting",
		},
		{
			UID: "yunirun-textfile-broken", Title: "指標の取り込みに失敗している",
			// 置き場のファイルが 1 つでも壊れると、その系列だけが黙って消える。
			// 消えた系列は max by (...) の対象から外れるだけなので、他の系列が
			// 健在なら「無データ」にもならず、何事も無いように見える。
			//
			// 実際に踏んだ: HELP の文言が他のファイルと食い違っていただけで
			// node exporter が解析に失敗し、その系列だけが出なくなった。
			// バックアップの見張りがそのまま効かなくなる。
			Expr: `max(node_textfile_scrape_error)`,
			Op:   "gt", Threshold: "0", For: "10m", Severity: "warning",
			Summary: "指標ファイルの取り込みに失敗している (見張っている値が欠けている可能性がある)",
			NoData:  "NoData",
		},
		{
			UID: "yunirun-metrics-blind", Title: "計測が届いていない",
			Expr: `up{job="haproxy"}`,
			Op:   "lt", Threshold: "1", For: "5m", Severity: "critical",
			// 見えないこと自体が問題なので、データが無い場合も鳴らす。
			Summary: "HAProxy の計測が取れていない (落ちているかどうかも分からない)",
			NoData:  "Alerting",
		},
	}
}

// GrafanaAlerting はアラート規則を書き出す。
func (s StackSpec) GrafanaAlerting() string {
	var b strings.Builder
	p := func(f string, v ...any) { fmt.Fprintf(&b, f+"\n", v...) }
	p("apiVersion: 1")
	p("groups:")
	p("  - orgId: 1")
	p("    name: yunirun")
	p("    folder: yunirun")
	p("    interval: 1m")
	p("    rules:")
	for _, r := range alertRules() {
		p("      - uid: %s", r.UID)
		p("        title: %q", r.Title)
		// B は閾値の判定。A の結果をこれで見る。
		p("        condition: B")
		p("        for: %s", r.For)
		p("        noDataState: %s", r.NoData)
		p("        execErrState: Alerting")
		p("        labels:")
		p("          severity: %s", r.Severity)
		p("        annotations:")
		p("          summary: %q", r.Summary)
		p("        data:")
		p("          - refId: A")
		p("            relativeTimeRange:")
		p("              from: 300")
		p("              to: 0")
		p("            datasourceUid: %s", PrometheusUID)
		p("            model:")
		p("              refId: A")
		p("              instant: true")
		p("              range: false")
		p("              editorMode: code")
		p("              expr: %q", r.Expr)
		p("          - refId: B")
		p("            datasourceUid: __expr__")
		p("            model:")
		p("              refId: B")
		p("              type: threshold")
		p("              expression: A")
		p("              conditions:")
		p("                - evaluator:")
		p("                    type: %s", r.Op)
		p("                    params: [%s]", r.Threshold)
	}
	return b.String()
}

// GrafanaContactPoints は送り先と振り分けを書き出す。
//
// 送り先を 1 つの webhook に寄せるのは、その先 (Discord なのかメールなのか) を
// yunirun が知らずに済むようにするため。変えるときにこちらを触らなくてよい。
func (s StackSpec) GrafanaContactPoints() string {
	var b strings.Builder
	p := func(f string, v ...any) { fmt.Fprintf(&b, f+"\n", v...) }
	p("apiVersion: 1")
	p("contactPoints:")
	p("  - orgId: 1")
	p("    name: yunirun")
	p("    receivers:")
	p("      - uid: yunirun-webhook")
	p("        type: webhook")
	p("        settings:")
	p("          url: %q", s.AlertWebhook)
	p("          httpMethod: POST")
	p("policies:")
	p("  - orgId: 1")
	p("    receiver: yunirun")
	p("    group_by: [alertname, proxy]")
	p("    group_wait: 30s")
	p("    group_interval: 5m")
	// 直っていないものを鳴らし続けない。半日ごとに思い出させる程度にする。
	p("    repeat_interval: 12h")
	return b.String()
}
