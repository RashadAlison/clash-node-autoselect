using Gtk;
using Control;

private int64 epoch () { return get_real_time () / 1000000; }

private string stamp (int64 at, string fmt = "%H:%M:%S") {
    if (at <= 0 || at > 253402300799L) return "—";
    return new DateTime.from_unix_local (at).format (fmt);
}

// Candidate probes run much less frequently than real checks on the active route.
private const int OLD_SAMPLE_SECONDS = 3600;
private const int HEALTH_TTL_SECONDS = 45;

private bool older_sample (int64 at) {
    return at > 0 && epoch () - at > OLD_SAMPLE_SECONDS;
}

private string local_time (int64 at) {
    bool today = stamp (at, "%Y%m%d") == stamp (epoch (), "%Y%m%d");
    return stamp (at, today ? "%H:%M:%S" : "%m-%d %H:%M");
}

// Only a check explicitly attributed to this exact node can establish route health.
// Neither a working controller nor a recent positive delay is evidence of that.
private class LineHealth : Object {
    public string summary = "线路待确认";
    public string short_name = "待确认";
    public string reason = "";
    public string tone = "neutral";
    public int64 at = 0;

    public LineHealth (Json.Object report, string current, bool online, bool monitoring) {
        unowned Json.Node? raw = report.get_member ("health");
        string state = "";
        if (current != "" && raw != null && raw.get_node_type () == Json.NodeType.OBJECT) {
            unowned Json.Object h = raw.get_object ();
            if (field (h, "node") == current) {
                state = field (h, "state");
                at = number (h, "at");
                reason = field (h, "reason");
            }
        }
        if (at < 0 || at > epoch ()) at = 0;
        if (!online || !monitoring) {
            string override_state = !online ? "offline" : "paused";
            if (state != override_state) reason = "";
            state = override_state;
        }
        if (state == "normal" || state == "degraded" || state == "checking" || state == "down") {
            if (at == 0) {
                reason = "暂无当前线路的出口检查时间";
                return;
            }
            if (epoch () - at > HEALTH_TTL_SECONDS) {
                state = "stale";
                reason = "等待新的出口检查结果";
            }
        }
        switch (state) {
            case "normal":
                summary = "线路正常"; short_name = "正常"; tone = "good"; break;
            case "degraded":
                summary = "线路轻微波动"; short_name = "轻微波动"; tone = "caution"; break;
            case "checking":
                summary = "网络异常，复核中"; short_name = "复核中"; tone = "caution"; break;
            case "down":
                summary = "线路不可用"; short_name = "不可用"; tone = "bad"; break;
            case "stale":
                summary = "出口数据过期"; short_name = "数据过期"; tone = "caution"; break;
            case "unknown":
                summary = "线路待检测"; short_name = "待检测"; break;
            case "offline":
                summary = "物理网络离线"; short_name = "网络离线"; break;
            case "paused":
                summary = "监测已暂停"; short_name = "监测暂停"; break;
            case "inconclusive":
                summary = "线路暂未确认"; short_name = "暂未确认"; break;
            default:
                reason = "等待当前线路的出口检查结果"; at = 0; break;
        }
    }
}

private void set_class (Widget w, string name, bool enable = true) {
    if (enable) w.get_style_context ().add_class (name);
    else w.get_style_context ().remove_class (name);
}

private Label caption (string text, string cls, int width = -1, float align = 0) {
    var w = new Label (text);
    w.xalign = align;
    if (width >= 0) w.width_request = width;
    w.ellipsize = Pango.EllipsizeMode.END;
    w.single_line_mode = true;
    set_class (w, cls);
    return w;
}


// A blank history is unknown, not 0%. Keep the exact fraction for sorting.
private string percentage (double fraction) {
    if (fraction < 0) return "—";
    if (fraction == 1) return "100%";
    if (fraction == 0) return "0%";
    if (fraction >= 0.9995) return ">99.9%";
    if (fraction < 0.0005) return "<0.1%";
    return "%.1f%%".printf (100 * fraction);
}

// Each failed sample gets a visible cross and breaks the line. No interpolation through errors.
private class Spark : DrawingArea {
    public int[] values = {};
    public Spark () {
        set_size_request (112, 30);
        valign = Align.CENTER;
    }
    public override bool draw (Cairo.Context cr) {
        int count = values.length;
        int w = get_allocated_width ();
        if (count == 0) {
            cr.set_source_rgb (0.8, 0.83, 0.82);
            cr.rectangle (w / 2 - 5, 15, 10, 1);
            cr.fill ();
            return false;
        }
        int low = int.MAX, high = 0;
        foreach (int val in values) {
            if (val <= 0) continue;
            low = int.min (low, val);
            high = int.max (high, val);
        }
        double scale = 18.0 / int.max (high - low, 40);
        bool previous = false;
        cr.set_line_cap (Cairo.LineCap.ROUND);
        cr.set_line_join (Cairo.LineJoin.ROUND);
        cr.set_line_width (1.8);
        for (int i = 0; i < count; i++) {
            double x = count == 1 ? w / 2 : 4 + i * (w - 8.0) / (count - 1);
            if (values[i] <= 0) {
                cr.stroke ();
                cr.set_source_rgb (0.80, 0.29, 0.22);
                cr.move_to (x - 2, 21); cr.line_to (x + 2, 25);
                cr.move_to (x - 2, 25); cr.line_to (x + 2, 21);
                cr.stroke ();
                previous = false;
                continue;
            }
            double y = 15 - (values[i] - (low + (double) high) / 2) * scale;
            cr.set_source_rgb (0.07, 0.57, 0.46);
            if (previous) cr.line_to (x, y);
            else cr.move_to (x, y);
            if (i == count - 1 || (!previous && values[i + 1] <= 0)) {
                cr.stroke ();
                cr.arc (x, y, 2.4, 0, 2 * Math.PI);
                cr.fill ();
            }
            previous = true;
        }
        cr.stroke ();
        return false;
    }
}

private class NodeRow : ListBoxRow {
    public string node_name;
    public string search_key;
    public string region;
    public string status;
    public int delay;
    public int64 delay_at;
    public int64 checked_at;
    public string sample_summary;
    public double success_rate = -1;
    public string success_tip;
    public bool is_current;
    public bool standby;
    private Label name_text = caption ("", "node-name");
    private Label source = caption ("", "secondary");
    private Label checked = caption ("", "secondary");
    private Label code = caption ("", "region", 72);
    private Label state = caption ("", "status", 76);
    private Label rate = caption ("", "rate", 76, 1);
    private Label latency = caption ("", "latency", 84, 1);
    private Label latency_time = caption ("", "secondary", 84, 1);
    private Spark spark = new Spark ();
    private Button action = new Button.with_label ("切换");
    public signal void choose ();

    public NodeRow (string name) {
        node_name = name;
        name_text.label = name;
        name_text.tooltip_text = name;
        var line = new Box (Orientation.HORIZONTAL, 12);
        var labels = new Box (Orientation.VERTICAL, 1);
        var metadata = new Box (Orientation.HORIZONTAL, 6);
        metadata.pack_start (source, false);
        checked.ellipsize = Pango.EllipsizeMode.NONE;
        metadata.pack_start (checked, false);
        labels.pack_start (name_text, false);
        labels.pack_start (metadata, false);
        line.pack_start (labels, true);
        line.pack_start (code, false);
        line.pack_start (state, false);
        line.pack_start (spark, false);
        line.pack_start (rate, false);
        var delay_box = new Box (Orientation.VERTICAL, 1);
        delay_box.valign = Align.CENTER;
        delay_box.pack_start (latency, false);
        delay_box.pack_start (latency_time, false);
        line.pack_start (delay_box, false);
        action.valign = Align.CENTER;
        action.width_request = 66;
        set_class (action, "switch");
        action.clicked.connect (() => choose ());
        line.pack_start (action, false);
        add (line);
        selectable = false;
        activatable = false;
        set_class (this, "node-row");
    }

    public void mark_disconnected () {
        state.label = "○  待确认";
        state.tooltip_text = "控制服务离线，当前线路状态待确认";
        set_class (state, "good", false);
        set_class (state, "bad", false);
        set_class (state, "caution", false);
    }

    public void update (Json.Object n, string current, bool usable, LineHealth health) {
        region = field (n, "region");
        if (region == "") region = "ZZ";
        string origin = field (n, "source");
        code.label = region_name (region);
        code.tooltip_text = region;
        checked_at = number (n, "at");
        source.label = origin == "" ? "来源未知" : origin;
        bool old_probe = older_sample (checked_at);
        source.tooltip_text = source.label + "   ·   最近探测 " + stamp (checked_at, "%m-%d %H:%M:%S");
        checked.label = (old_probe ? "较早  " : "·  ") + local_time (checked_at);
        set_class (checked, "caution", old_probe);
        checked.tooltip_text = source.tooltip_text;
        search_key = (node_name + " " + origin + " " + region + " " + code.label).casefold ();
        Json.Array samples = items (n, "samples");
        // Count every sample, including the prefix outside the 32-point sparkline.
        int total = (int) samples.get_length ();
        int count = int.min (32, total);
        int passed = 0;
        int[] seq = new int[count];
        var tip = new StringBuilder ("最近探测 " + stamp (checked_at, "%m-%d %H:%M:%S"));
        for (int j = 0; j < total; j++) {
            unowned Json.Node sample = samples.get_element (j);
            int ms = 0;
            if (sample.get_value_type () == typeof (int64))
                ms = (int) sample.get_int ().clamp (0, int.MAX);
            else if (sample.get_value_type () == typeof (double) && sample.get_double () > 0)
                ms = (int) sample.get_double ().clamp (1, int.MAX);
            if (ms > 0) passed++;
            int i = j - (total - count);
            if (i < 0) continue;
            seq[i] = ms;
            if (i % 8 == 0) tip.append ("\n");
            tip.append (ms > 0 ? "%d ms  ".printf (ms) : "失败  ");
        }
        success_rate = total == 0 ? -1.0 : (double) passed / total;
        success_tip = total == 0 ? "尚无检测记录" : "成功 %d 次，共检测 %d 次".printf (passed, total);
        sample_summary = total == 0 ? "暂无样本" : "%d / %d 次成功".printf (passed, total);
        rate.label = percentage (success_rate);
        rate.tooltip_text = success_tip;
        set_class (rate, "bad", success_rate == 0);
        int latest = count > 0 ? seq[count - 1] : -1;
        spark.values = (owned) seq;
        spark.tooltip_text = tip.str;
        spark.queue_draw ();

        // The final sample can be a failure. Never pair an older delay with that timestamp.
        delay = (int) number (n, "last_ms").clamp (0, int.MAX);
        delay_at = number (n, "last_at");
        if (!n.has_member ("last_ms") && !n.has_member ("last_at") && latest > 0) {
            delay = latest;
            delay_at = checked_at;
        }
        if (delay <= 0 || delay_at <= 0 || delay_at > epoch ()) {
            delay = latest == 0 ? 0 : -1;
            delay_at = 0;
        }
        bool old_delay = older_sample (delay_at);
        latency.label = delay > 0 ? "%d ms".printf (delay) : "—";
        if (old_delay) {
            bool today = stamp (delay_at, "%Y%m%d") == stamp (epoch (), "%Y%m%d");
            latency_time.label = "较早 " + stamp (delay_at, today ? "%H:%M" : "%m-%d");
        } else latency_time.label = local_time (delay_at);
        latency.tooltip_text = delay_at > 0 ? "最近有效延迟  " + stamp (delay_at, "%m-%d %H:%M:%S") : "暂无有效延迟";
        latency_time.tooltip_text = latency.tooltip_text;
        set_class (latency, "fast", !old_delay && delay > 0 && delay < 200);
        set_class (latency, "muted-delay", old_delay || delay <= 0);
        set_class (latency_time, "caution", old_delay);

        is_current = current == node_name;
        standby = flag (n, "standby");
        int64 until = number (n, "isolated");
        if (is_current) status = "当前";
        else if (until > epoch ()) status = "隔离中";
        else if (old_probe) status = "探测较早";
        else if (latest < 0 || checked_at <= 0 || checked_at > epoch ()) status = "待检测";
        else if (latest == 0) status = "探测失败";
        else status = standby ? "备用" : "有响应";
        state.label = "●  " + (is_current ? health.short_name : status);
        if (is_current) state.tooltip_text = health.summary + "  " + health.reason;
        else if (status == "隔离中") state.tooltip_text = "隔离至 " + stamp (until, "%m-%d %H:%M:%S");
        else state.tooltip_text = (standby && status != "备用" ? "备用节点  ·  " : "") + status + "  ·  " + source.tooltip_text;
        set_class (state, "good", is_current ? health.tone == "good" : status == "备用");
        set_class (state, "bad", is_current ? health.tone == "bad" : status == "探测失败" || status == "隔离中");
        set_class (state, "caution", is_current ? health.tone == "caution" : old_probe);
        set_class (this, "current", is_current);
        action.label = is_current ? "使用中" : "切换";
        action.sensitive = !is_current && usable && status != "隔离中";
        if (is_current) action.tooltip_text = null;
        else if (status == "隔离中") action.tooltip_text = state.tooltip_text;
        else action.tooltip_text = usable ? null : "连接恢复后可切换节点";
        action.get_accessible ().set_name ((is_current ? "正在使用 " : "切换至 ") + node_name);
    }
}

private class Dashboard : ApplicationWindow {
    private Stack pages = new Stack ();
    private ListBox rows = new ListBox ();
    private ListBox history_rows = new ListBox ();
    private HashTable<string, NodeRow> index = new HashTable<string, NodeRow> (str_hash, str_equal);
    private SearchEntry query = new SearchEntry ();
    private ComboBoxText region = new ComboBoxText ();
    private ComboBoxText status = new ComboBoxText ();
    private ComboBoxText order = new ComboBoxText ();
    private Box hero = new Box (Orientation.HORIZONTAL, 14);
    private Label title_text = caption ("正在连接…", "hero-title");
    private Label detail = caption ("正在读取本地服务状态", "hero-detail");
    private Label link_status = caption ("连接中", "hero-status");
    private Label delay_text = caption ("—", "metric", 124, 0.5f);
    private Label current_rate = caption ("—", "metric", 102, 0.5f);
    private Label reserve = caption ("—", "metric", 82, 0.5f);
    private Label delay_when = caption ("—", "metric-note", 124, 0.5f);
    private Label sample_count = caption ("—", "metric-note", 102, 0.5f);
    private Label node_count = caption ("—", "metric-note", 82, 0.5f);
    private Label counter = caption ("", "secondary");
    private Label update_time = caption ("", "secondary");
    private Label notice = caption ("", "notice");
    private Label empty_nodes = new Label ("正在读取节点…");
    private Button refresh = new Button.from_icon_name ("view-refresh-symbolic", IconSize.BUTTON);
    private Button scope = new Button.with_label ("候选范围");
    private Json.Object? pool;
    private Button usage = new Button ();
    private Json.Object? probes;
    private Button resume = new Button.with_label ("恢复自动");
    private Box protection = new Box (Orientation.HORIZONTAL, 12);
    private Label remaining = caption ("", "warning");
    private string revision = "";
    private string current = "";
    private string last_regions = "";
    private string last_events = "";
    private string search_text = "";
    private int64 until = 0;
    private bool ready = false;
    private bool stopped = false;
    private bool minimized = false;
    private bool updating = false;
    private uint ticker = 0;
    private uint poll = 0;
    private Cancellable? pending;
    private int64 operation_started = 0;
    private string operation_label = "";
    private int event_count = 0;
    private bool confirming = false;

    public Dashboard (Gtk.Application app) {
        Object (application: app, title: "节点优选");
        set_default_size (930, 665);
        set_size_request (760, 470);
        icon_name = "node-autoselect";
        set_class (this, "dashboard");
        var top = new HeaderBar ();
        top.show_close_button = true;
        top.decoration_layout = ":minimize,maximize,close";
        top.title = "节点优选";
        var identity = new Box (Orientation.HORIZONTAL, 9);
        try {
            icon = new Gdk.Pixbuf.from_resource_at_scale ("/org/clashnode/desktop/node-autoselect.svg", 30, 30, true);
            identity.add (new Gtk.Image.from_pixbuf (icon));
        } catch (Error e) { /* A minimal installation can lack the SVG loader. */ }
        identity.add (caption ("节点优选", "brand"));
        top.pack_start (identity);
        var nav = new StackSwitcher ();
        nav.stack = pages;
        set_class (nav, "nav");
        top.custom_title = nav;
        refresh.tooltip_text = "刷新状态 (F5)";
        refresh.clicked.connect (() => run_request.begin ("status"));
        top.pack_end (refresh);
        scope.no_show_all = true;
        scope.clicked.connect (edit_pool);
        top.pack_end (scope);
        set_titlebar (top);
        var layout = new Box (Orientation.VERTICAL, 0);
        layout.margin_start = layout.margin_end = 20;
        layout.margin_top = 15;
        add (layout);
        var summary = new Box (Orientation.VERTICAL, 2);
        summary.pack_start (link_status, false);
        summary.pack_start (title_text, false);
        summary.pack_start (detail, false);
        hero.pack_start (summary, true);
        set_class (hero, "hero");
        hero.pack_start (new Separator (Orientation.VERTICAL), false);
        hero.pack_start (metric ("最近有效延迟", delay_text, delay_when), false);
        hero.pack_start (new Separator (Orientation.VERTICAL), false);
        hero.pack_start (metric ("探测成功率", current_rate, sample_count), false);
        hero.pack_start (new Separator (Orientation.VERTICAL), false);
        hero.pack_start (metric ("备用节点", reserve, node_count), false);
        layout.pack_start (hero, false);
        protection.pack_start (remaining, true);
        protection.pack_end (resume, false);
        resume.clicked.connect (() => confirm (""));
        set_class (protection, "protection");
        layout.pack_start (protection, false);
        layout.pack_start (notice, false);
        layout.pack_start (pages, true);
        pages.add_titled (node_page (), "nodes", "节点列表");
        pages.add_titled (event_page (), "history", "切换记录");
        pages.notify["visible-child-name"].connect (() => {
            title = pages.visible_child_name == "history" ? "节点优选 · 切换记录" : "节点优选";
            count_visible ();
        });
        var bottom = new Box (Orientation.HORIZONTAL, 12);
        bottom.height_request = 37;
        bottom.pack_start (counter, true);
        usage.no_show_all = true;
        usage.valign = Align.CENTER;
        usage.tooltip_text = "查看今日常规延迟探测次数，调整每日预算和探测间隔";
        usage.clicked.connect (edit_probes);
        set_class (usage, "probe-usage");
        bottom.set_center_widget (usage);
        bottom.pack_end (update_time, false);
        layout.pack_end (bottom, false);
        destroy.connect (() => {
            stopped = true;
            stop_refresh ();
            if (pending != null) pending.cancel ();
        });
        window_state_event.connect ((event) => {
            minimized = (event.new_window_state & Gdk.WindowState.ICONIFIED) != 0;
            schedule ();
            return false;
        });
        map.connect (schedule);
        unmap.connect (stop_refresh);
        key_press_event.connect ((e) => {
            bool ctrl = (e.state & Gdk.ModifierType.CONTROL_MASK) != 0;
            if (e.keyval == Gdk.Key.F5) run_request.begin ("status");
            else if (e.keyval == Gdk.Key.Escape) {
                if (query.text.length > 0) query.text = "";
                else close ();
            } else if (ctrl && e.keyval == Gdk.Key.w) close ();
            else if (ctrl && e.keyval == Gdk.Key.f) {
                pages.visible_child_name = "nodes";
                query.grab_focus ();
            } else return false;
            return true;
        });
        top.show_all ();
        layout.show_all ();
        nav.child_focus (DirectionType.TAB_FORWARD);
        protection.hide ();
        notice.hide ();
    }

    public void present_page (bool history) {
        pages.visible_child_name = history ? "history" : "nodes";
        present ();
    }

    private Box metric (string label, Label value, Label note) {
        var box = new Box (Orientation.VERTICAL, 1);
        box.valign = Align.CENTER;
        box.pack_start (caption (label, "hero-detail", -1, 0.5f), false);
        box.pack_start (value, false);
        box.pack_start (note, false);
        return box;
    }

    private ScrolledWindow scroll (ListBox list, string empty) {
        var sw = new ScrolledWindow (null, null);
        sw.set_policy (PolicyType.NEVER, PolicyType.AUTOMATIC);
        list.selection_mode = SelectionMode.NONE;
        Label msg = list == rows ? empty_nodes : new Label (empty);
        set_class (msg, "muted");
        msg.show ();
        list.set_placeholder (msg);
        sw.add (list);
        return sw;
    }

    private Button sort_heading (string label, string key, int width = -1, float align = 0, bool high_first = false) {
        var button = new Button ();
        set_class (button, "sort-heading");
        var text = caption (label + " ↕", "small", width, align);
        button.add (text);
        button.tooltip_text = "按" + label + "排序，再次点击可反向排列";
        string asc = key + "-asc";
        string desc = key + "-desc";
        button.clicked.connect (() => {
            if (order.active_id == asc) order.active_id = desc;
            else if (order.active_id == desc) order.active_id = asc;
            else order.active_id = high_first ? desc : asc;
        });
        order.changed.connect (() => {
            bool up = order.active_id == asc;
            bool down = order.active_id == desc;
            text.label = label + (up ? " ↑" : down ? " ↓" : " ↕");
            set_class (text, "good", up || down);
        });
        return button;
    }

    private Box node_page () {
        var page = new Box (Orientation.VERTICAL, 0);
        var tools = new Box (Orientation.HORIZONTAL, 10);
        tools.margin_top = tools.margin_bottom = 14;
        query.placeholder_text = "搜索节点、地区或来源";
        query.search_changed.connect (() => {
            search_text = query.text.strip ().casefold ();
            filter ();
        });
        tools.pack_start (query, true);
        region.append_text ("全部地区");
        region.active = 0;
        region.changed.connect (filter);
        tools.pack_start (region, false);
        foreach (string s in new string[] {"全部状态", "当前", "备用", "有响应", "隔离中", "探测失败", "待检测", "探测较早"})
            status.append_text (s);
        status.active = 0;
        status.changed.connect (filter);
        tools.pack_start (status, false);
        order.append ("smart", "智能排序");
        order.append ("delay-asc", "延迟升序");
        order.append ("delay-desc", "延迟降序");
        order.append ("name-asc", "名称升序");
        order.append ("time-desc", "最近探测");
        order.append ("rate-desc", "成功率降序");
        order.append ("rate-asc", "成功率升序");
        order.append ("name-desc", "名称降序");
        order.append ("region-asc", "地区升序");
        order.append ("region-desc", "地区降序");
        order.append ("status-asc", "状态升序");
        order.append ("status-desc", "状态降序");
        order.append ("time-asc", "最早探测");
        order.active = 0;
        order.changed.connect (() => rows.invalidate_sort ());
        tools.pack_end (order, false);
        page.pack_start (tools, false);

        var table = new Box (Orientation.VERTICAL, 0);
        set_class (table, "table");
        var head = new Box (Orientation.HORIZONTAL, 12);
        set_class (head, "heading");
        var names = new Box (Orientation.HORIZONTAL, 9);
        names.pack_start (sort_heading ("节点", "name"), false);
        names.pack_start (sort_heading ("探测时间", "time", -1, 0, true), false);
        head.pack_start (names, true);
        head.pack_start (sort_heading ("地区", "region", 72), false);
        head.pack_start (sort_heading ("状态", "status", 76), false);
        var trend = caption ("探测趋势", "small", 112, 0.5f);
        trend.tooltip_text = "从左到右为最近的节点探测，红叉表示该次未响应。当前线路状态由出口检查确定。";
        head.pack_start (trend, false);
        head.pack_start (sort_heading ("成功率", "rate", 76, 1, true), false);
        head.pack_start (sort_heading ("有效延迟", "delay", 84, 1), false);
        head.pack_start (caption ("操作", "small", 66, 0.5f), false);
        table.pack_start (head, false);
        table.pack_start (scroll (rows, "没有符合条件的节点"), true);
        page.pack_start (table, true);
        rows.set_filter_func ((r) => matches ((NodeRow) r));
        rows.set_sort_func ((a, b) => compare ((NodeRow) a, (NodeRow) b));
        return page;
    }

    private Box event_page () {
        var page = new Box (Orientation.VERTICAL, 0);
        page.margin_top = 15;
        set_class (page, "table");
        var head = new Box (Orientation.HORIZONTAL, 16);
        set_class (head, "heading");
        head.pack_start (caption ("时间", "small", 140), false);
        head.pack_start (caption ("类型", "small", 100), false);
        head.pack_start (caption ("切换详情 / 原因", "small"), true);
        head.pack_start (caption ("结果", "small", 90), false);
        page.pack_start (head, false);
        page.pack_start (scroll (history_rows, "还没有切换记录"), true);
        return page;
    }

    private bool matches (NodeRow r) {
        // A standby remains discoverable even when a warning replaces its badge.
        string? selected = status.get_active_text ();
        return (region.active <= 0 || r.region == region.active_id)
            && (status.active <= 0 || selected == r.status || (selected == "备用" && r.standby))
            && (search_text == "" || search_text in r.search_key);
    }

    private int compare (NodeRow a, NodeRow b) {
        unowned string key = order.active_id;
        int direction = key.has_suffix ("-desc") ? -1 : 1;
        if (key == "smart") {
            if (a.is_current != b.is_current) return a.is_current ? -1 : 1;
            if (a.standby != b.standby) return a.standby ? -1 : 1;
        }
        if (key.has_prefix ("time-")) {
            if ((a.checked_at > 0) != (b.checked_at > 0)) return a.checked_at > 0 ? -1 : 1;
            if (a.checked_at != b.checked_at) return a.checked_at < b.checked_at ? -direction : direction;
        } else if (key.has_prefix ("rate-")) {
            if ((a.success_rate < 0) != (b.success_rate < 0)) return a.success_rate < 0 ? 1 : -1;
            if (a.success_rate != b.success_rate) return a.success_rate < b.success_rate ? -direction : direction;
        } else if (key.has_prefix ("region-") && a.region != b.region) {
            return direction * region_name (a.region).collate (region_name (b.region));
        } else if (key.has_prefix ("status-") && a.status != b.status) {
            return direction * a.status.collate (b.status);
        } else if (key == "smart" || key.has_prefix ("delay-")) {
            if ((a.delay > 0) != (b.delay > 0)) return a.delay > 0 ? -1 : 1;
            if (a.delay != b.delay) return a.delay < b.delay ? -direction : direction;
        }
        return (key == "name-desc" ? -1 : 1) * a.node_name.collate (b.node_name);
    }

    private void filter () {
        if (updating) return;
        rows.invalidate_filter ();
        count_visible ();
    }

    private void count_visible () {
        if (pages.visible_child_name == "history") {
            counter.label = "共 %d 条记录".printf (event_count);
            return;
        }
        int visible_rows = 0;
        index.foreach ((k, v) => { if (matches (v)) visible_rows++; });
        counter.label = "显示 %d / %u 个节点".printf (visible_rows, index.size ());
        if (pool != null && field (pool, "mode") != "all")
            counter.label += "    ·    " + PoolDialog.summary (pool);
    }

    private string reason_text (string reason) {
        switch (reason) {
            case "primary": return "主线路连续检查失败，已触发应急恢复";
            case "slow": return "主线路连续响应缓慢，已复测候选节点";
            case "stream": return "多次请求断流，已复核当前出口";
            case "chatgpt": return "服务请求异常，主线路复核未通过";
            case "manual": return "运维恢复请求，主线路复核未通过";
            case "current node is unhealthy": return "当前节点未通过健康检查";
            case "candidate passed repeated confirmation": return "多次确认候选节点达到改善门槛";
            case "degraded fallback": return "健康节点不足，尝试应急候选";
            default: return reason;
        }
    }

    private void history (Json.Object report) {
        Json.Array data = items (report, "events");
        var node = new Json.Node (Json.NodeType.ARRAY);
        node.set_array (data);
        string encoded = Json.to_string (node, false);
        if (encoded == last_events) return;
        last_events = encoded;
        foreach (Widget w in history_rows.get_children ()) w.destroy ();
        event_count = 0;
        for (uint i = 0; i < data.get_length () && event_count < 200; i++) {
            unowned Json.Node item = data.get_element (i);
            if (item.get_node_type () != Json.NodeType.OBJECT) continue;
            unowned Json.Object e = item.get_object ();
            var row = new ListBoxRow ();
            set_class (row, "node-row");
            row.activatable = false;
            var line = new Box (Orientation.HORIZONTAL, 16);
            line.pack_start (caption (stamp (number (e, "at"), "%m-%d  %H:%M:%S"), "secondary", 140), false);
            line.pack_start (caption (field (e, "kind"), "node-name", 100), false);
            var info = new Box (Orientation.VERTICAL, 1);
            string origin = field (e, "old");
            string change = (origin.length == 0 ? "原节点未记录" : origin) + "   →   " + field (e, "new");
            string reason = reason_text (field (e, "reason"));
            info.tooltip_text = change + "\n" + reason;
            info.pack_start (caption (change, "node-name"), false);
            info.pack_start (caption (reason, "secondary"), false);
            line.pack_start (info, true);
            string result = field (e, "result");
            var badge = caption (result, result == "成功" ? "good" : "bad", 90);
            badge.tooltip_text = result;
            line.pack_start (badge, false);
            row.add (line);
            history_rows.add (row);
            event_count++;
        }
        history_rows.show_all ();
    }

    private void update_status (Json.Object report) {
        updating = true;
        current = field (report, "current");
        revision = field (report, "revision");
        until = number (report, "until");
        bool online = flag (report, "online");
        bool monitoring = flag (report, "monitoring");
        ready = online && monitoring && revision != "";
        pool = PoolDialog.read_pool (report);
        scope.visible = pool != null;
        if (pool != null) scope.tooltip_text = PoolDialog.summary (pool);
        probes = ProbeDialog.read_probes (report);
        usage.visible = probes != null;
        if (probes != null) usage.label = "探测设置    ·    今日 " + ProbeDialog.usage (probes);
        title_text.label = current == "" ? "未选择节点" : current;
        title_text.tooltip_text = current;
        var health = new LineHealth (report, current, online, monitoring);
        set_class (hero, "offline", health.tone == "neutral");
        set_class (hero, "route-warning", health.tone == "caution");
        set_class (hero, "route-down", health.tone == "bad");
        string check_time = health.at > 0 ? "出口检查 " + local_time (health.at) : "暂无出口检查时间";
        link_status.label = "●  " + health.summary + "    ·    " + check_time;
        link_status.tooltip_text = health.summary + "    ·    " + check_time + "\n" + health.reason;
        string mode = field (report, "mode");
        if (mode == "linked") mode = "%d 个策略组联动".printf ((int) number (report, "groups"));
        else if (mode == "automatic") mode = "自动优选";
        else if (mode == "independent" || mode == "single") mode = "单策略组";
        else if (mode == "manual") mode = "手动选择";
        string explanation = health.reason != "" ? health.reason : (monitoring ? "正在监测" : "监测已暂停");
        detail.label = explanation + (mode != "" ? "    ·    " + mode : "");
        detail.tooltip_text = detail.label;
        delay_text.label = "—";
        delay_when.label = "暂无记录";
        delay_when.tooltip_text = null;
        set_class (delay_when, "older", false);
        sample_count.label = "暂无样本";
        current_rate.label = "—";
        current_rate.tooltip_text = "当前节点暂无检测记录";
        int standby_count = 0;
        var seen = new HashTable<string, bool> (str_hash, str_equal);
        var codes = new HashTable<string, bool> (str_hash, str_equal);
        Json.Array nodes = items (report, "nodes");
        for (uint i = 0; i < nodes.get_length () && seen.size () < 2048; i++) {
            unowned Json.Node item = nodes.get_element (i);
            if (item.get_node_type () != Json.NodeType.OBJECT) continue;
            unowned Json.Object n = item.get_object ();
            string name = field (n, "name");
            if (name == "" || seen.contains (name)) continue;
            seen[name] = true;
            NodeRow? row = index.lookup (name);
            bool fresh = row == null;
            if (fresh) {
                row = new NodeRow (name);
                row.choose.connect ((r) => confirm (r.node_name));
                index[name] = row;
            }
            row.update (n, current, ready, health);
            if (fresh) {
                rows.add (row);
                row.show_all ();
            }
            if (row.is_current) {
                if (row.delay > 0) {
                    delay_text.label = "%d ms".printf (row.delay);
                    bool old = older_sample (row.delay_at);
                    delay_when.label = (old ? "较早  " : "") + local_time (row.delay_at);
                    delay_when.tooltip_text = "有效探测  " + stamp (row.delay_at, "%m-%d %H:%M:%S");
                    set_class (delay_when, "older", old);
                }
                sample_count.label = row.sample_summary;
                current_rate.label = percentage (row.success_rate);
                current_rate.tooltip_text = row.success_tip;
            }
            if (row.standby) standby_count++;
            codes[row.region] = true;
        }
        index.foreach_remove ((k, r) => {
            if (seen.contains (k)) return false;
            r.destroy ();
            return true;
        });
        reserve.label = standby_count.to_string ();
        node_count.label = "共 %u 个节点".printf (index.size ());
        var names = codes.get_keys ();
        names.sort (strcmp);
        var key = new StringBuilder ();
        foreach (unowned string code in names) key.append (code + "\n");
        if (last_regions != key.str) {
            last_regions = key.str;
            string? selected = region.active_id;
            region.remove_all ();
            region.append_text ("全部地区");
            foreach (unowned string code in names) region.append (code, region_name (code));
            if (selected == null || !region.set_active_id (selected)) region.active = 0;
        }
        history (report);
        updating = false;
        rows.invalidate_sort ();
        filter ();
        bool limited = pool != null && field (pool, "mode") != "all";
        if (limited && current != "" && nodes.get_length () <= 2048 && !seen.contains (current)) {
            detail.label = "当前线路仍在使用，已不在候选范围内";
            detail.tooltip_text = detail.label + "\n" + explanation;
        }
        if (limited && index.size () == 0)
            empty_nodes.label = "当前规则没有匹配节点，请编辑候选范围或恢复全部";
        else empty_nodes.label = index.size () == 0 ? "服务尚未提供节点" : "没有符合条件的节点";
        update_time.label = "更新于 " + stamp (epoch ()) + "   ·   每 15 秒刷新";
        show_notice (field (report, "message"));
        tick ();
    }

    private void show_notice (string text, string tone = "error") {
        set_class (notice, "working", tone == "working");
        set_class (notice, "done", tone == "done");
        notice.label = text;
        notice.tooltip_text = text;
        notice.visible = text != "";
    }

    private void edit_pool () {
        if (!ready || pool == null || pending != null || confirming) return;
        string captured = revision;
        confirming = true;
        var dialog = new PoolDialog (this, pool, captured, current);
        dialog.response.connect ((resp) => {
            Json.Object? selection = dialog.selection;
            confirming = false;
            dialog.destroy ();
            if (!stopped && ready && resp == ResponseType.ACCEPT && selection != null)
                run_request.begin ("set_pool", captured, "", selection);
        });
        dialog.show_all ();
    }

    private void edit_probes () {
        if (probes == null || pending != null || confirming) return;
        string captured = revision;
        confirming = true;
        var dialog = new ProbeDialog (this, probes, ready);
        dialog.response.connect ((resp) => {
            confirming = false;
            if (!stopped && ready && resp == ResponseType.ACCEPT)
                run_request.begin ("set_probes", captured, "", dialog.settings ());
            dialog.destroy ();
        });
        dialog.show_all ();
    }

    private void confirm (string target) {
        if (!ready || pending != null || confirming) return;
        bool restore = target == "";
        string captured = revision;
        confirming = true;
        var dialog = new MessageDialog (this, DialogFlags.MODAL | DialogFlags.DESTROY_WITH_PARENT,
            MessageType.QUESTION, ButtonsType.NONE, "%s", restore ? "恢复自动选择？" : "切换当前节点？");
        dialog.use_markup = false;
        dialog.secondary_use_markup = false;
        dialog.secondary_text = restore ? "将结束手动保护，允许后台服务自动选择节点。" :
            "当前节点：%s\n目标节点：%s\n\n切换可能会短暂中断现有连接。".printf (current, target);
        dialog.add_button ("取消", ResponseType.CANCEL);
        var ok = dialog.add_button (restore ? "恢复自动" : "确认切换", ResponseType.ACCEPT);
        set_class (ok, "suggested-action");
        dialog.set_default_response (ResponseType.CANCEL);
        dialog.response.connect ((resp) => {
            confirming = false;
            dialog.destroy ();
            if (!stopped && resp == ResponseType.ACCEPT)
                run_request.begin (restore ? "resume" : "switch", captured, target);
        });
        dialog.show ();
    }

    private void tick () {
        if (operation_started > 0) {
            int elapsed = (int) ((get_monotonic_time () - operation_started) / 1000000);
            show_notice ("已等待 %d 秒    ·    %s，请勿重复提交。".printf (elapsed, operation_label), "working");
        }
        int seconds = (int) (until - epoch ()).clamp (0, int.MAX);
        protection.visible = seconds > 0;
        resume.sensitive = ready && pending == null;
        scope.sensitive = ready && pending == null;
        usage.sensitive = pending == null;
        if (seconds > 0) remaining.label = "手动保护中    %02d:%02d:%02d 后恢复自动选择".printf (
            seconds / 3600, seconds / 60 % 60, seconds % 60);
    }

    private void stop_refresh () {
        if (poll != 0) { Source.remove (poll); poll = 0; }
        if (ticker != 0) { Source.remove (ticker); ticker = 0; }
    }

    private void schedule () {
        if (minimized || stopped || !get_mapped ()) { stop_refresh (); return; }
        if (poll != 0) return;
        run_request.begin ("status");
        poll = Timeout.add_seconds (15, () => { run_request.begin ("status"); return Source.CONTINUE; });
        ticker = Timeout.add_seconds (1, () => { if (protection.visible || operation_started > 0) tick (); return Source.CONTINUE; });
    }

    private async void run_request (string op, string rev = "", string target = "", Json.Object? selection = null) {
        if (stopped || confirming || pending != null) return;
        var token = new Cancellable ();
        pending = token;
        bool reload = op != "status";
        // A commit can include verification and rollback. Only the status call is short.
        uint timeout = Timeout.add (reload ? 55000 : 4000, () => {
            token.cancel ();
            return Source.CONTINUE;
        });
        refresh.sensitive = false;
        scope.sensitive = false;
        usage.sensitive = false;
        resume.sensitive = false;
        if (reload) {
            operation_started = get_monotonic_time ();
            if (op == "set_pool") operation_label = "正在保存候选范围";
            else if (op == "set_probes") operation_label = "正在保存探测设置";
            else if (op == "switch") operation_label = "正在切换至 " + target;
            else operation_label = "正在恢复自动选择";
            rows.sensitive = false;
            tick ();
        }
        string warning = "";
        string completion = "";
        try {
            Json.Object result = yield Control.request (op, rev, target, token, selection);
            if (stopped) return;
            if (!flag (result, "ok")) {
                warning = field (result, "message");
                if (warning == "") warning = "服务拒绝了本次请求，请刷新状态。";
            }
            else if (!reload) update_status (result);
            else {
                completion = field (result, "message");
                if (completion == "") {
                    if (op == "set_pool") completion = "候选范围已更新";
                    else if (op == "set_probes") completion = "探测设置已保存";
                    else completion = op == "switch" ? "节点切换完成" : "已恢复自动选择";
                }
            }
        } catch (Error e) {
            if (stopped) return;
            if (e is IOError.CANCELLED) {
                if (op == "set_pool") warning = "保存超时，请核对最新候选范围，避免重复提交。";
                else if (op == "set_probes") warning = "保存超时，请核对最新探测设置，避免重复提交。";
                else if (reload) warning = "等待 55 秒后仍未收到结果。请核对当前节点和切换记录，避免重复提交。";
                else warning = "读取状态超时，稍后将自动刷新。";
            }
            else if (e is IOError.PERMISSION_DENIED) warning = "无法验证控制服务身份或访问权限不足。";
            else if (e is IOError.INVALID_DATA || e is Json.ParserError) warning = "控制服务返回了无法识别的数据。";
            else warning = "暂时无法连接本地控制服务，将自动重试。";
        } finally {
            Source.remove (timeout);
            pending = null;
            operation_started = 0;
            if (!stopped) {
                refresh.sensitive = true;
                if (warning != "") {
                    show_notice (warning);
                    if (!reload) {
                        ready = false;
                        if (index.size () == 0) empty_nodes.label = "连接恢复后将在这里显示节点";
                        set_class (hero, "route-warning", false);
                        set_class (hero, "route-down", false);
                        set_class (hero, "offline");
                        link_status.label = "○  服务离线，线路待确认";
                        link_status.tooltip_text = link_status.label;
                        NodeRow? active = index.lookup (current);
                        if (active != null) active.mark_disconnected ();
                        title_text.label = current == "" ? "未连接" : current;
                        detail.label = current == "" ? "等待本地服务" : "当前显示上次获取的数据";
                        detail.tooltip_text = detail.label;
                        rows.sensitive = false;
                    }
                } else if (!reload) {
                    rows.sensitive = true;
                } else {
                    show_notice ("正在核对最新状态…", "working");
                }
                tick ();
            }
        }
        if (reload && !stopped && get_mapped () && !minimized) {
            yield run_request ("status");
            if (!stopped && warning != "") show_notice (warning);
            else if (!stopped && ready && !notice.visible) show_notice (completion, "done");
        }
    }
}

// Resolve the actual dashboard even while a modal confirmation has the focus.
private void present_dashboard (Gtk.Application app, bool history) {
    foreach (Gtk.Window w in app.get_windows ()) {
        if (w is Dashboard) {
            ((Dashboard) w).present_page (history);
            return;
        }
    }
    new Dashboard (app).present_page (history);
}

int main (string[] args) {
    compact_heaps ();
    Environment.set_variable ("GDK_GL", "disable", false);
    Environment.set_application_name ("节点优选");
    var app = new Gtk.Application ("org.clashnode.Desktop", ApplicationFlags.HANDLES_COMMAND_LINE);
    app.add_main_option ("history", 0, OptionFlags.NONE, OptionArg.NONE, "直接打开切换记录", null);
    app.startup.connect (() => {
        var css = new CssProvider ();
        css.load_from_resource ("/org/clashnode/desktop/node-ui.css");
        StyleContext.add_provider_for_screen (Gdk.Screen.get_default (), css, STYLE_PROVIDER_PRIORITY_APPLICATION);
    });
    app.activate.connect (() => present_dashboard (app, false));
    app.command_line.connect ((command) => {
        present_dashboard (app, command.get_options_dict ().contains ("history"));
        return 0;
    });
    return app.run (args);
}
