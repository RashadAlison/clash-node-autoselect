// Shared exact-value picker. Search and batch actions never alter hidden rows.
using Gtk;
using Control;

private class PoolPicker : Box {
    private Gtk.ListStore store = new Gtk.ListStore (6, typeof (string), typeof (bool), typeof (string),
        typeof (string), typeof (string), typeof (string));
    private HashTable<string, bool> known = new HashTable<string, bool> (str_hash, str_equal);
    private string field_name;
    private string title;
    private string query = "";
    private Label tally = new Label ("");
    public Label tab = new Label ("");
    public HashTable<string, bool> chosen = new HashTable<string, bool> (str_hash, str_equal);
    public signal void changed ();

    public PoolPicker (string title, string key, Json.Object pool, HashTable<string, string> options) {
        Object (orientation: Orientation.VERTICAL, spacing: 8);
        this.title = title;
        field_name = key;
        tab.width_request = 68;
        margin_top = 12;
        foreach (unowned Json.Node n in items (pool, key).get_elements ())
            chosen[n.get_string ()] = true;
        var keys = options.get_keys ();
        keys.sort (strcmp);
        foreach (unowned string id in keys) {
            known[id] = true;
            append_choice (id, options[id]);
        }
        foreach (unowned string id in chosen.get_keys ())
            if (!known.contains (id)) append_choice (id, "暂不可用");

        var filter = new TreeModelFilter (store, null);
        filter.set_visible_func (matches);
        var search = new SearchEntry ();
        search.placeholder_text = key == "regions" ? "搜索地区名称或代码" :
            key == "sources" ? "搜索来源" : "搜索节点名称、地区或来源";
        search.changed.connect (() => {
            query = search.text.strip ().casefold ();
            filter.refilter ();
        });
        pack_start (search, false);
        var batch = new Box (Orientation.HORIZONTAL, 5);
        foreach (string text in new string[] {"勾选结果", "取消勾选", "反选"}) {
            var action = new Button.with_label (text);
            set_class (action, "batch");
            action.clicked.connect (() => apply_batch (action.label));
            batch.pack_start (action, false);
        }
        set_class (tally, "muted");
        batch.pack_end (tally, false);
        pack_start (batch, false);

        var view = new TreeView.with_model (filter);
        view.headers_visible = false;
        view.enable_search = false;
        view.tooltip_column = 4;
        view.activate_on_single_click = true;
        var toggle = new CellRendererToggle ();
        toggle.activatable = false;
        view.insert_column_with_attributes (-1, "勾选", toggle, "active", 1);
        var name = new CellRendererText ();
        name.ellipsize = Pango.EllipsizeMode.END;
        name.ypad = 7;
        var names = new TreeViewColumn.with_attributes (title, name, "text", 2);
        names.expand = true;
        view.append_column (names);
        var detail = new CellRendererText ();
        detail.ellipsize = Pango.EllipsizeMode.END;
        detail.xalign = 1.0f;
        detail.foreground = "#5b726d";
        var info = new TreeViewColumn.with_attributes ("信息", detail, "text", 3);
        info.sizing = TreeViewColumnSizing.FIXED;
        info.fixed_width = 165;
        view.append_column (info);
        view.row_activated.connect ((path) => {
            TreeIter iter;
            if (store.get_iter (out iter, filter.convert_path_to_child_path (path))) {
                mark (iter, "反选");
                refresh ();
            }
        });
        var scroll = new ScrolledWindow (null, null);
        scroll.set_policy (PolicyType.NEVER, PolicyType.AUTOMATIC);
        scroll.shadow_type = ShadowType.IN;
        scroll.add (view);
        pack_start (scroll, true);
        refresh ();
    }

    private void append_choice (string id, string detail) {
        string label = field_name == "regions" ? "%s  ·  %s".printf (region_name (id), id) : id;
        string info = label + (detail == "" ? "" : "    " + detail);
        TreeIter iter;
        // GTK interprets the tooltip column as markup, unlike cell text.
        store.insert_with_values (out iter, -1, 0, id, 1, chosen.contains (id), 2, label, 3, detail,
            4, Markup.escape_text (info), 5, info.casefold ());
    }

    private bool matches (TreeModel model, TreeIter iter) {
        if (query == "") return true;
        string text;
        model.get (iter, 5, out text);
        return text.contains (query);
    }

    private void mark (TreeIter iter, string action) {
        string id;
        store.get (iter, 0, out id);
        bool select = action == "反选" ? !chosen.contains (id) : action == "勾选结果";
        if (select) chosen[id] = true;
        else chosen.remove (id);
        store.set (iter, 1, select);
    }

    private void apply_batch (string action) {
        store.foreach ((model, path, iter) => {
            if (matches (model, iter)) mark (iter, action);
            return false;
        });
        refresh ();
    }

    private void refresh () {
        tab.label = chosen.size () == 0 ? title : "%s %u".printf (title, chosen.size ());
        tally.label = "已选 %u 项".printf (chosen.size ());
        changed ();
    }

    public bool write_to (Json.Object pool) {
        bool unavailable = false;
        var data = new Json.Array ();
        var keys = chosen.get_keys ();
        keys.sort (strcmp);
        foreach (unowned string id in keys) {
            data.add_string_element (id);
            if (!known.contains (id)) unavailable = true;
        }
        if (chosen.size () > 0 || field_name == "names") pool.set_array_member (field_name, data);
        return unavailable;
    }
}
