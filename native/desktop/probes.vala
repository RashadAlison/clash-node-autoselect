using Gtk;
using Control;

private class ProbeDialog : Gtk.Dialog {
    private const string[] KEYS = { "daily_limit", "interval_minutes", "standby_seconds", "full_hours" };
    private const int[] MINIMUM = { 0, 5, 60, 6 };
    private const int[] MAXIMUM = { 1000000, 180, 180, 24 };
    private const int[] DEFAULTS = { 15000, 30, 120, 12 };
    private SpinButton[] inputs = {};

    public static Json.Object? read_probes (Json.Object report) {
        unowned Json.Node? raw = report.get_member ("probes");
        if (raw == null || raw.get_node_type () != Json.NodeType.OBJECT) return null;
        unowned Json.Object p = raw.get_object ();
        if (field (p, "day").length != 10) return null;
        unowned Json.Node? settings = p.get_member ("settings");
        if (settings == null || settings.get_node_type () != Json.NodeType.OBJECT) return null;
        for (int i = 0; i < KEYS.length; i++) {
            unowned Json.Node? n = settings.get_object ().get_member (KEYS[i]);
            if (n == null || n.get_value_type () != typeof (int64) ||
                n.get_int () < MINIMUM[i] || n.get_int () > MAXIMUM[i]) return null;
        }
        foreach (string key in new string[] { "scheduled", "standby", "recovery", "manual", "last_full", "deferred" }) {
            unowned Json.Node? n = p.get_member (key);
            if (n == null || n.get_value_type () != typeof (int64) || n.get_int () < 0) return null;
        }
        return p;
    }

    public static string usage (Json.Object p) {
        int64 limit = number (p.get_object_member ("settings"), "daily_limit");
        int64 total = number (p, "scheduled") + number (p, "standby");
        return total.to_string () + (limit == 0 ? " 次，已暂停" : " / " + limit.to_string () + " 次");
    }

    private Box summary (Json.Object p) {
        var box = new Box (Orientation.VERTICAL, 8);
        set_class (box, "probe-summary");
        var headline = new Box (Orientation.HORIZONTAL, 12);
        headline.pack_start (caption ("常规探测    " + usage (p), "preview-title"), true);
        headline.pack_end (caption (field (p, "day"), "muted"), false);
        box.pack_start (headline, false);
        double limit = number (p.get_object_member ("settings"), "daily_limit");
        var bar = new ProgressBar ();
        bar.fraction = limit == 0 ? 0 : ((number (p, "scheduled") + number (p, "standby")) / limit).clamp (0, 1);
        box.pack_start (bar, false);
        box.pack_start (caption ("定时优选 %s 次    ·    备用维护 %s 次".printf (
            number (p, "scheduled").to_string (), number (p, "standby").to_string ()), "muted"), false);
        box.pack_start (caption ("预算外    故障恢复 %s 次    ·    手动操作 %s 次".printf (
            number (p, "recovery").to_string (), number (p, "manual").to_string ()), "muted"), false);
        box.pack_start (new Separator (Orientation.HORIZONTAL), false);
        box.pack_start (caption ("上次全池检查    %s    ·    当前暂缓探测 %s 个节点".printf (
            stamp (number (p, "last_full"), "%m-%d %H:%M"), number (p, "deferred").to_string ()), "muted"), false);
        return box;
    }

    public ProbeDialog (Gtk.Window parent, Json.Object p, bool writable) {
        Object (transient_for: parent, title: "探测设置", modal: true, destroy_with_parent: true, resizable: false);
        set_class (this, "pool-editor");
        var box = get_content_area ();
        box.margin = 18;
        box.spacing = 12;
        box.width_request = 462;
        box.pack_start (caption ("主池延迟探测", "pool-title"), false);
        box.pack_start (summary (p), false);
        box.pack_start (caption ("以上次数不含主线出口健康检查和专线探测。", "muted"), false);
        var grid = new Grid ();
        grid.column_spacing = 12;
        grid.row_spacing = 9;
        grid.sensitive = writable;
        string[] labels = { "每日常规预算", "定时优选间隔", "备用维护间隔", "全池检查间隔" };
        string[] units = { "次", "分钟", "秒", "小时" };
        for (int i = 0; i < KEYS.length; i++) {
            var label = caption (labels[i], "preview-title");
            label.hexpand = true;
            var input = new SpinButton.with_range (MINIMUM[i], MAXIMUM[i], i == 0 ? 100 : 1);
            input.update_policy = SpinButtonUpdatePolicy.IF_VALID;
            input.width_chars = 8;
            input.value = number (p.get_object_member ("settings"), KEYS[i]);
            input.get_accessible ().set_name (labels[i] + "（" + units[i] + "）");
            grid.attach (label, 0, i);
            grid.attach (caption ("%d – %d".printf (MINIMUM[i], MAXIMUM[i]), "muted", 88, 1), 1, i);
            grid.attach (input, 2, i);
            grid.attach (caption (units[i], "muted", 38), 3, i);
            inputs += input;
        }
        box.pack_start (grid, false);
        box.pack_start (caption ("预算设为 0 或已用完时，暂停常规探测，故障恢复仍可用。", "muted"), false);
        var actions = new Box (Orientation.HORIZONTAL, 10);
        if (writable) {
            var reset = new Button.with_label ("恢复默认");
            reset.clicked.connect (() => {
                for (int i = 0; i < inputs.length; i++) inputs[i].value = DEFAULTS[i];
            });
            actions.pack_start (reset, false);
        }
        actions.pack_end (caption (writable ? "保存设置不会立即触发测速。" : "当前为只读状态。", "muted"), false);
        box.pack_start (actions, false);
        add_button (writable ? "取消" : "关闭", ResponseType.CANCEL);
        if (writable) set_class (add_button ("确认保存", ResponseType.ACCEPT), "suggested-action");
        set_default_response (ResponseType.CANCEL);
    }

    public Json.Object settings () {
        var result = new Json.Object ();
        for (int i = 0; i < inputs.length; i++) {
            inputs[i].update ();
            result.set_int_member (KEYS[i], inputs[i].get_value_as_int ());
        }
        return result;
    }
}
