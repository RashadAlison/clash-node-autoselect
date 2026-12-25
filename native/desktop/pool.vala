// Only the backend persists the rules. Preview uses the same snapshot as the write.
using Gtk;
using Control;

private class PoolDialog : Gtk.Dialog {
    private ComboBoxText mode = new ComboBoxText ();
    private ComboBoxText show_result = new ComboBoxText ();
    private SearchEntry find_result = new SearchEntry ();
    private Notebook tabs = new Notebook ();
    private CheckButton match_all = new CheckButton.with_label ("地区、来源、关键词须同时满足");
    private TextView keywords = new TextView ();
    private Label keyword_tab = new Label ("关键词");
    private Label hint = new Label ("");
    private Label note = new Label ("");
    private Label count = new Label ("");
    private TreeView preview = new TreeView ();
    private PoolPicker nodes;
    private PoolPicker regions;
    private PoolPicker sources;
    private PoolPicker exceptions;
    private Json.Array names;
    private Json.Array metadata;
    private string revision;
    private string original_mode;
    private string original_terms = "";
    private bool extended;
    public Json.Object? selection { get; private set; }

    public static Json.Object? read_pool (Json.Object report) {
        unowned Json.Node? raw = report.get_member ("pool");
        if (raw == null || raw.get_node_type () != Json.NodeType.OBJECT) return null;
        unowned Json.Object pool = raw.get_object ();
        string id = field (pool, "mode");
        if (id != "all" && id != "include" && id != "exclude") return null;
        foreach (string key in new string[] {"available", "names", "regions", "sources", "keywords", "exceptions"}) {
            unowned Json.Node? list = pool.get_member (key);
            if (list == null && key != "names" && key != "available") continue;
            if (list == null || list.get_node_type () != Json.NodeType.ARRAY) return null;
            foreach (unowned Json.Node n in list.get_array ().get_elements ())
                if (n.get_value_type () != typeof (string) || n.get_string ().strip () == "") return null;
        }
        if (pool.has_member ("metadata")) {
            Json.Array meta = items (pool, "metadata");
            if (meta.get_length () != items (pool, "available").get_length ()) return null;
            foreach (unowned Json.Node n in meta.get_elements ())
                if (n.get_node_type () != Json.NodeType.OBJECT) return null;
        }
        return pool;
    }

    public static string summary (Json.Object pool) {
        string id = field (pool, "mode");
        if (id == "all") return "使用全部可用节点";
        return id == "include" ? "只选命中项" : "排除命中项";
    }

    public PoolDialog (Gtk.Window parent, Json.Object pool, string revision, string current) {
        Object (transient_for: parent, title: "候选范围", modal: true, destroy_with_parent: true);
        this.revision = revision;
        original_mode = field (pool, "mode");
        names = items (pool, "available");
        metadata = items (pool, "metadata");
        extended = pool.has_member ("metadata") || (names.get_length () == 0 &&
            (pool.has_member ("regions") || pool.has_member ("sources") ||
             pool.has_member ("keywords") || pool.has_member ("exceptions")));
        set_class (this, "pool-editor");
        set_default_size (826, 576);
        var box = get_content_area ();
        box.margin = 18;
        box.spacing = 12;
        var top = new Box (Orientation.HORIZONTAL, 12);
        top.pack_start (caption ("候选范围", "pool-title"), false);
        mode.append ("all", "全部节点");
        mode.append ("include", "只选命中项");
        mode.append ("exclude", "排除命中项");
        mode.active_id = original_mode;
        mode.get_accessible ().set_name ("候选方式");
        top.pack_start (mode, false);
        var reset = new Button.with_label ("恢复全部");
        reset.clicked.connect (() => mode.active_id = "all");
        top.pack_end (reset, false);
        box.pack_start (top, false);
        var body = new Box (Orientation.HORIZONTAL, 16);
        var left = new Box (Orientation.VERTICAL, 9);
        left.set_size_request (438, -1);
        tabs.show_border = false;
        left.pack_start (tabs, true);
        var details = new HashTable<string, string> (str_hash, str_equal);
        var location = new HashTable<string, int> (str_hash, str_equal);
        var origin = new HashTable<string, int> (str_hash, str_equal);
        for (uint i = 0; i < names.get_length (); i++) {
            string name = names.get_string_element (i);
            string detail = name == current ? "当前" : "";
            if (extended) {
                unowned Json.Object meta = metadata.get_object_element (i);
                string region = field (meta, "region", "ZZ");
                string source = field (meta, "source");
                location[region] = location[region] + 1;
                if (source != "") origin[source] = origin[source] + 1;
                if (detail != "") detail += " · ";
                detail += region_name (region);
                if (source != "") detail += " · " + source;
            }
            details[name] = detail;
        }
        nodes = picker ("节点", "names", pool, details);
        if (extended) {
            regions = picker ("地区", "regions", pool, totals (location));
            sources = picker ("来源", "sources", pool, totals (origin));
            add_keywords (pool);
            exceptions = picker ("例外", "exceptions", pool, details);
            match_all.active = flag (pool, "match_all");
            match_all.toggled.connect (update_selection);
            left.pack_start (match_all, false);
        }
        hint.xalign = 0;
        set_class (hint, "muted");
        left.pack_start (hint, false);
        body.pack_start (left, true);
        body.pack_start (new Separator (Orientation.VERTICAL), false);
        body.pack_start (preview_pane (), true);
        box.pack_start (body, true);
        note.xalign = 0;
        box.pack_start (note, false);
        add_button ("取消", ResponseType.CANCEL);
        set_class (add_button ("确认保存", ResponseType.ACCEPT), "suggested-action");
        set_default_response (ResponseType.CANCEL);
        mode.changed.connect (update_selection);
        update_selection ();
    }

    private HashTable<string, string> totals (HashTable<string, int> counts) {
        var result = new HashTable<string, string> (str_hash, str_equal);
        counts.foreach ((key, n) => result[key] = "%d 个节点".printf (n));
        return result;
    }

    private PoolPicker picker (string title, string key, Json.Object pool, HashTable<string, string> options) {
        var page = new PoolPicker (title, key, pool, options);
        tabs.append_page (page, page.tab);
        page.changed.connect (update_selection);
        return page;
    }

    private void add_keywords (Json.Object pool) {
        var page = new Box (Orientation.VERTICAL, 10);
        page.margin_top = 12;
        page.pack_start (caption ("名称包含任一关键词即命中，不区分大小写。", "muted"), false);
        var scroll = new ScrolledWindow (null, null);
        scroll.shadow_type = ShadowType.IN;
        keywords.wrap_mode = WrapMode.WORD_CHAR;
        keywords.left_margin = keywords.right_margin = keywords.top_margin = 10;
        var text = new StringBuilder ();
        foreach (unowned Json.Node item in items (pool, "keywords").get_elements ())
            text.append (item.get_string () + "\n");
        original_terms = text.str;
        keywords.buffer.text = original_terms;
        keywords.buffer.changed.connect (update_selection);
        scroll.add (keywords);
        page.pack_start (scroll, true);
        page.pack_start (caption ("每行输入一个关键词，也可用逗号分隔。", "muted"), false);
        keyword_tab.width_request = 68;
        tabs.append_page (page, keyword_tab);
    }

    private Box preview_pane () {
        var box = new Box (Orientation.VERTICAL, 10);
        box.set_size_request (280, -1);
        var bar = new Box (Orientation.HORIZONTAL, 8);
        bar.pack_start (caption ("生效预览", "preview-title"), false);
        set_class (count, "count");
        bar.pack_end (count, false);
        box.pack_start (bar, false);
        var tools = new Box (Orientation.HORIZONTAL, 6);
        show_result.append_text ("全部");
        show_result.append_text ("入选");
        show_result.append_text ("排除");
        show_result.active = 0;
        show_result.changed.connect (update_selection);
        tools.pack_start (show_result, false);
        find_result.width_chars = 8;
        find_result.placeholder_text = "查找节点";
        find_result.search_changed.connect (update_selection);
        tools.pack_start (find_result, true);
        box.pack_start (tools, false);
        preview.headers_visible = false;
        preview.tooltip_column = 3;
        var label = new CellRendererText ();
        label.ellipsize = Pango.EllipsizeMode.END;
        label.ypad = 7;
        var names_column = new TreeViewColumn.with_attributes ("节点", label, "text", 0);
        names_column.expand = true;
        preview.append_column (names_column);
        preview.insert_column_with_attributes (-1, "结果", new CellRendererText (), "text", 1, "foreground", 2);
        var scroll = new ScrolledWindow (null, null);
        scroll.set_policy (PolicyType.NEVER, PolicyType.AUTOMATIC);
        scroll.shadow_type = ShadowType.IN;
        scroll.add (preview);
        box.pack_start (scroll, true);
        return box;
    }

    private uint render_results (string id, string[] words) {
        var model = new Gtk.ListStore (4, typeof (string), typeof (string), typeof (string), typeof (string));
        string query = find_result.text.strip ().casefold ();
        uint kept = 0;
        int categories = 0;
        if (extended && regions.chosen.size () > 0) categories++;
        if (extended && sources.chosen.size () > 0) categories++;
        if (words.length > 0) categories++;
        for (uint i = 0; i < names.get_length (); i++) {
            string name = names.get_string_element (i);
            bool hit = nodes.chosen.contains (name);
            bool exception = extended && id != "all" && exceptions.chosen.contains (name);
            if (extended && !hit && categories > 0) {
                unowned Json.Object meta = metadata.get_object_element (i);
                int matched = 0;
                if (regions.chosen.contains (field (meta, "region", "ZZ"))) matched++;
                if (sources.chosen.contains (field (meta, "source"))) matched++;
                string lower = name.down ();
                foreach (string word in words) {
                    if (lower.contains (word)) { matched++; break; }
                }
                hit = match_all.active ? matched == categories : matched > 0;
            }
            bool keep = id == "all" || ((id == "include") == (hit && !exception));
            if (keep) kept++;
            if ((show_result.active == 1 && !keep) || (show_result.active == 2 && keep)
                    || !name.casefold ().contains (query)) continue;
            TreeIter iter;
            string result = keep ? "入选" : "排除";
            if (exception) result = keep ? "例外保留" : "例外排除";
            model.insert_with_values (out iter, -1, 0, name, 1, result, 2, keep ? "#087360" : "#96503c",
                3, Markup.escape_text (name));
        }
        preview.model = model;
        count.label = "入选 %u / %u".printf (kept, names.get_length ());
        return kept;
    }

    private void update_selection () {
        string id = mode.active_id;
        bool editing = id != "all";
        tabs.sensitive = match_all.sensitive = editing;
        if (!editing) hint.label = "选择“只选命中项”或“排除命中项”即可编辑。";
        else if (!extended) hint.label = "当前后台仅支持按节点名称设置范围。";
        else if (id == "include") hint.label = "单独勾选的节点直接命中，例外节点始终排除。";
        else hint.label = "单独勾选的节点直接命中，例外节点始终保留。";

        var pool = new Json.Object ();
        pool.set_string_member ("mode", id);
        var terms = new Json.Array ();
        var seen = new HashTable<string, bool> (str_hash, str_equal);
        string[] words = {};
        if (extended) {
            string text = keywords.buffer.text;
            // Existing single terms may contain literal commas. Leave them intact
            // when the user only edits another tab.
            if (text != original_terms) text = text.replace ("，", ",").replace (",", "\n");
            foreach (string part in text.split ("\n")) {
                string term = part.strip ();
                string lower = term.down ();
                if (term == "" || seen.contains (lower)) continue;
                seen[lower] = true;
                terms.add_string_element (term);
                words += lower;
            }
            keyword_tab.label = words.length == 0 ? "关键词" : "关键词 %d".printf (words.length);
        }
        bool stale = false;
        bool empty = nodes.chosen.size () == 0;
        if (editing) {
            stale = nodes.write_to (pool);
            if (extended) {
                if (regions.write_to (pool)) stale = true;
                if (sources.write_to (pool)) stale = true;
                if (exceptions.write_to (pool)) stale = true;
                if (words.length > 0) pool.set_array_member ("keywords", terms);
                if (match_all.active) pool.set_boolean_member ("match_all", true);
                empty = empty && regions.chosen.size () == 0 && sources.chosen.size () == 0 && words.length == 0;
            }
        } else pool.set_array_member ("names", new Json.Array ());
        uint n = render_results (id, words);
        selection = null;
        if (editing && stale && id != original_mode) note.label = "切换方式前，请取消勾选暂不可用的项目。";
        else if (editing && empty) note.label = extended ? "请至少选择一个节点、地区、来源，或输入名称关键词。" : "请至少选择一个节点。";
        else if (editing && n == 0) note.label = "请至少保留一个当前可用的节点。";
        else if (request_line ("set_pool", revision, "", pool).length > 8192)
            note.label = "规则过长，请减少勾选或缩短关键词。";
        else {
            selection = pool;
            if (!editing) note.label = "保存后，所有当前和新增的可用节点都可参与优选。";
            else note.label = extended ? "同类条件满足任一项即可，搜索仅筛选列表。" : "搜索只筛选列表，不会清除其他勾选。";
        }
        set_class (note, "invalid", selection == null);
        set_response_sensitive (ResponseType.ACCEPT, selection != null);
    }
}
