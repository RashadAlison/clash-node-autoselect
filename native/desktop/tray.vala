// Independent session-bus tray. No GTK, JSON parser or background polling in this process.
private const string NAME = "org.clashnode.Tray";
private const string WATCHER = "org.kde.StatusNotifierWatcher";
private MainLoop loop;
private string ui_path;

// XFCE may use a private session bus. Only the systemd client connects
// to the user manager bus. Each managed process inherits the desktop bus.
private const string MANAGED = "CLASH_NODE_TRAY_UNIT";
private bool supervised;
private bool quitting;

private Subprocess run_unit (string command, string? unit, bool history = false) throws Error {
    var launcher = new SubprocessLauncher (SubprocessFlags.NONE);
    string runtime = Environment.get_user_runtime_dir ();
    launcher.setenv ("DBUS_SESSION_BUS_ADDRESS", "unix:path=" + runtime + "/bus", true);
    string[] argv = { "/usr/bin/systemd-run", "--user", "--quiet", "--collect", "--service-type=exec" };
    foreach (string key in new string[] {"DBUS_SESSION_BUS_ADDRESS", "DISPLAY", "XAUTHORITY",
            "WAYLAND_DISPLAY", "XDG_CURRENT_DESKTOP", "XDG_SESSION_TYPE", "GTK_IM_MODULE",
            "XMODIFIERS", "NODE_SOCKET", "HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME",
            "XDG_DATA_HOME", "GSETTINGS_BACKEND", "GIO_USE_VFS", "GTK_USE_PORTAL",
            "NO_AT_BRIDGE", "GDK_BACKEND", "GTK_THEME"}) {
        string? value = Environment.get_variable (key);
        if (value != null) argv += "--setenv=" + key + "=" + value;
    }
    if (unit != null) {
        argv += "--unit=" + unit;
        argv += "--description=节点优选托盘";
        argv += "--setenv=" + MANAGED + "=" + unit;
        argv += "--property=Restart=on-failure";
        argv += "--property=RestartForceExitStatus=SIGTERM SIGINT SIGHUP SIGPIPE";
        argv += "--property=RestartSec=3s";
        argv += "--property=RestartSteps=4";
        argv += "--property=RestartMaxDelaySec=60s";
        argv += "--property=StartLimitIntervalSec=60s";
        argv += "--property=StartLimitBurst=8";
        argv += "--property=TimeoutStopSec=5s";
    } else {
        // Keep open windows alive across tray restarts and upgrades.
        argv += "--description=节点优选管理窗口";
    }
    argv += "--";
    argv += command;
    if (history) argv += "--history";
    return launcher.spawnv (argv);
}

private void open_window (bool history = false) {
    try {
        string[] argv = { ui_path };
        if (history) argv += "--history";
        var child = supervised ? run_unit (ui_path, null, history) : new Subprocess.newv (argv, SubprocessFlags.NONE);
        child.wait_check_async.begin (null, (obj, result) => {
            try { child.wait_check_async.end (result); } catch (Error e) { warning ("节点窗口启动或运行失败"); }
        });
    } catch (Error e) { warning ("无法启动节点窗口"); }
}

// A panel may advertise its name before exporting the registration object.
// Retry only while registration is pending and discard replies from old owners.
private class Registration : Object {
    private DBusConnection bus;
    private uint timer;
    private uint generation;
    private uint delay;
    private string? owner;

    public Registration (DBusConnection bus) { this.bus = bus; }

    public void change (string? name) {
        generation++;
        if (timer != 0) { Source.remove (timer); timer = 0; }
        owner = name;
        delay = 1;
        if (owner != null) register_item (generation);
    }

    private void register_item (uint serial) {
        bus.call.begin (owner, "/StatusNotifierWatcher", WATCHER, "RegisterStatusNotifierItem",
            new Variant ("(s)", NAME), null, DBusCallFlags.NONE, 5000, null,
            (obj, res) => {
                try {
                    bus.call.end (res);
                    if (serial == generation) message ("托盘已向桌面面板注册");
                } catch (Error e) {
                    if (serial != generation || owner == null || bus.is_closed ()) return;
                    if (delay == 1) warning ("面板注册暂时失败，稍后重试");
                    timer = Timeout.add_seconds (delay, () => {
                        timer = 0;
                        if (serial == generation) register_item (serial);
                        return Source.REMOVE;
                    });
                    delay = uint.min (30, delay * 2);
                }
            });
    }
}

[DBus (name = "org.kde.StatusNotifierItem")]
private class Item : Object {
    public string category { owned get { return "ApplicationStatus"; } }
    public string id { owned get { return "clash-node-autoselect"; } }
    public string title { owned get { return "节点优选"; } }
    public string status { owned get { return "Active"; } }
    public uint window_id { get { return 0; } }
    public string icon_name { owned get { return "node-autoselect"; } }
    public string icon_theme_path { owned get { return Path.get_dirname (ui_path); } }
    public ObjectPath menu { owned get { return new ObjectPath ("/Menu"); } }
    public bool item_is_menu { get { return false; } }

    public void activate (int x, int y) throws DBusError, IOError { open_window (); }
    public void secondary_activate (int x, int y) throws DBusError, IOError { open_window (); }
    public void context_menu (int x, int y) throws DBusError, IOError { }
    public void scroll (int delta, string orientation) throws DBusError, IOError { }
}

[DBus (name = "com.canonical.dbusmenu")]
private class TrayMenu : Object {
    public uint version { get { return 4; } }
    public string text_direction { owned get { return "ltr"; } }
    public string status { owned get { return "normal"; } }

    private Variant menu_props (int id) {
        var props = new VariantBuilder (new VariantType ("a{sv}"));
        if (id == 0)
            props.add ("{sv}", "children-display", new Variant.string ("submenu"));
        else {
            string label = id == 1 ? "打开节点优选" : id == 3 ? "切换记录" : "退出托盘";
            props.add ("{sv}", "label", new Variant.string (label));
            props.add ("{sv}", "enabled", new Variant.boolean (true));
            props.add ("{sv}", "visible", new Variant.boolean (true));
        }
        return props.end ();
    }
    private Variant branch (int id, int depth) {
        var children = new VariantBuilder (new VariantType ("av"));
        if (id == 0 && depth != 0) {
            // Keep the original menu IDs stable even when a panel caches the old layout.
            foreach (int i in new int[] { 1, 3, 2 })
                children.add_value (new Variant.variant (branch (i, 0)));
        }
        return new Variant ("(i@a{sv}@av)", id, menu_props (id), children.end ());
    }
    public void get_layout (int parent_id, int recursion_depth, string[] property_names,
            out uint revision, [DBus (signature = "(ia{sv}av)")] out Variant layout) throws DBusError, IOError {
        revision = 2;
        layout = branch (parent_id, recursion_depth);
    }
    public void get_group_properties (int[] ids, string[] names,
            [DBus (signature = "a(ia{sv})")] out Variant result) throws DBusError, IOError {
        var builder = new VariantBuilder (new VariantType ("a(ia{sv})"));
        for (int i = 0; i <= 3; i++)
            if (ids.length == 0 || i in ids) builder.add ("(i@a{sv})", i, menu_props (i));
        result = builder.end ();
    }
    public new Variant get_property (int id, string name) throws DBusError, IOError {
        Variant? val = menu_props (id).lookup_value (name, null);
        if (val == null) throw new DBusError.INVALID_ARGS ("未知菜单属性");
        return val;
    }
    public bool about_to_show (int id) throws DBusError, IOError { return false; }
    public void about_to_show_group (int[] ids, out int[] updates, out int[] errors) throws DBusError, IOError {
        updates = {}; errors = {};
    }
    private void handle (int id, string name) {
        if (name != "clicked") return;
        if (id == 1 || id == 3) open_window (id == 3);
        if (id == 2 && !quitting) {
            quitting = true;
            message ("从菜单退出托盘，本次会话不自动重启");
            Idle.add (() => { loop.quit (); return Source.REMOVE; });
        }
    }
    public void event (int id, string name, Variant data, uint timestamp) throws DBusError, IOError {
        handle (id, name);
    }
    public int[] event_group ([DBus (signature = "a(isvu)")] Variant group) throws DBusError, IOError {
        for (size_t i = 0; i < group.n_children (); i++) {
            Variant entry = group.get_child_value (i);
            handle (entry.get_child_value (0).get_int32 (), entry.get_child_value (1).get_string ());
        }
        return {};
    }
}

private bool already_running (DBusConnection bus) throws Error {
    var result = bus.call_sync ("org.freedesktop.DBus", "/org/freedesktop/DBus",
        "org.freedesktop.DBus", "NameHasOwner", new Variant ("(s)", NAME),
        new VariantType ("(b)"), DBusCallFlags.NONE, 2000);
    return result.get_child_value (0).get_boolean ();
}

int main (string[] args) {
    compact_heaps ();
    try {
        string exe = FileUtils.read_link ("/proc/self/exe");
        ui_path = Path.build_filename (Path.get_dirname (exe), "node-ui");
        string? address = Environment.get_variable ("DBUS_SESSION_BUS_ADDRESS");
        if (address != null && address.has_prefix ("unix:") &&
                FileUtils.test (Environment.get_user_runtime_dir () + "/bus", FileTest.EXISTS)) {
            string unit = "clash-node-tray-" + Checksum.compute_for_string (ChecksumType.SHA256, address).substring (0, 16) + ".service";
            supervised = Environment.get_variable (MANAGED) == unit;
            if (!supervised) {
                var probe = Bus.get_sync (BusType.SESSION);
                if (already_running (probe)) return 0;
                var start = run_unit (exe, unit);
                start.wait ();
                // A concurrent login/reconnect may have created the unit first.
                if (start.get_successful () || already_running (probe)) return 0;
                warning ("用户服务暂不可用，托盘启动未完成");
                return 1;
            }
        }

        DBusConnection bus;
        try {
            bus = Bus.get_sync (BusType.SESSION);
        } catch (IOError e) {
            // The private XFCE bus can disappear during the restart delay.
            if (supervised && (e is IOError.NOT_FOUND || e is IOError.CONNECTION_REFUSED)) {
                message ("原桌面会话已结束，停止重启托盘");
                return 0;
            }
            throw e;
        }
        bus.set_exit_on_close (false);
        var item = new Item ();
        var menu = new TrayMenu ();
        var registration = new Registration (bus);
        bus.register_object ("/StatusNotifierItem", item);
        bus.register_object ("/Menu", menu);
        loop = new MainLoop ();
        bool acquired = false;
        bool lost = false;
        bus.on_closed.connect (() => {
            message ("桌面会话总线已关闭，托盘结束");
            loop.quit ();
        });
        Bus.own_name_on_connection (bus, NAME, BusNameOwnerFlags.DO_NOT_QUEUE, (conn, name) => {
            acquired = true;
            Bus.watch_name_on_connection (conn, WATCHER, BusNameWatcherFlags.NONE,
                (c, service, owner) => registration.change (owner),
                () => registration.change (null));
        }, () => {
            lost = acquired && !bus.is_closed () && !quitting;
            if (lost) warning ("托盘总线名称意外丢失");
            loop.quit ();
        });
        loop.run ();
        if (!bus.is_closed ()) bus.flush_sync ();
        return lost ? 1 : 0;
    } catch (Error e) { stderr.printf ("托盘启动或会话连接失败。\n"); return 1; }
}
