// All reads go through the per-user control socket. The desktop never contacts a controller.
namespace Control {
    public const int MAX_REPLY = 2 * 1024 * 1024;

    public string field (Json.Object o, string key, string fallback = "") {
        unowned Json.Node? n = o.get_member (key);
        return n != null && n.get_value_type () == typeof (string) ? n.get_string () : fallback;
    }

    public int64 number (Json.Object o, string key) {
        unowned Json.Node? n = o.get_member (key);
        return n != null && n.get_value_type () == typeof (int64) ? n.get_int () : 0;
    }

    public bool flag (Json.Object o, string key) {
        unowned Json.Node? n = o.get_member (key);
        return n != null && n.get_value_type () == typeof (bool) && n.get_boolean ();
    }

    public Json.Array items (Json.Object o, string key) {
        unowned Json.Node? n = o.get_member (key);
        if (n != null && n.get_node_type () == Json.NodeType.ARRAY) return n.get_array ();
        return new Json.Array ();
    }

    public string request_line (string op, string revision, string target, Json.Object? selection) {
        var payload = new Json.Object ();
        payload.set_int_member ("v", 1);
        payload.set_string_member ("op", op);
        if (op == "switch") payload.set_string_member ("target", target);
        if (op == "set_pool" && selection != null) payload.set_object_member ("pool", selection);
        if (op == "set_probes" && selection != null) payload.set_object_member ("settings", selection);
        if (op != "status") payload.set_string_member ("revision", revision);
        var root = new Json.Node (Json.NodeType.OBJECT);
        root.set_object (payload);
        return Json.to_string (root, false) + "\n";
    }

    public async Json.Object request (string op, string revision, string target, Cancellable cancel,
                                     Json.Object? selection = null) throws Error {
        string line = request_line (op, revision, target, selection);

        string path = Environment.get_variable ("NODE_SOCKET") ??
            "/run/clash-node-autoselect-native/control.sock";
        var client = new SocketClient ();
        client.enable_proxy = false;
        var conn = yield client.connect_async (new UnixSocketAddress (path), cancel);
        // Check the connected endpoint, so a socket replacement cannot race this check.
        if (conn.socket.get_credentials ().get_unix_user () != Posix.geteuid ())
            throw new IOError.PERMISSION_DENIED ("控制服务的用户身份不符");
        size_t sent;
        yield conn.output_stream.write_all_async (line.data, Priority.DEFAULT, cancel, out sent);
        var buf = new StringBuilder ();
        bool ended = false;
        while (!ended) {
            Bytes chunk = yield conn.input_stream.read_bytes_async (16384, Priority.DEFAULT, cancel);
            unowned uint8[] bytes = chunk.get_data ();
            int i = 0;
            if (bytes.length == 0) throw new IOError.INVALID_DATA ("响应不完整");
            for (; i < bytes.length; i++) {
                if (bytes[i] == 0) throw new IOError.INVALID_DATA ("无效响应");
                if (bytes[i] == '\n') { ended = true; break; }
            }
            if (buf.len + i > MAX_REPLY) throw new IOError.INVALID_DATA ("响应过长");
            buf.append_len ((string) bytes, i);
        }
        if (!buf.str.validate ()) throw new IOError.INVALID_DATA ("响应编码异常");
        var parser = new Json.Parser ();
        parser.load_from_data (buf.str, (ssize_t) buf.len);
        unowned Json.Node? reply = parser.get_root ();
        if (reply == null || reply.get_node_type () != Json.NodeType.OBJECT)
            throw new IOError.INVALID_DATA ("无法识别的响应");
        unowned Json.Object data = reply.get_object ();
        if (number (data, "v") != 1 || !data.has_member ("ok"))
            throw new IOError.INVALID_DATA ("控制服务版本不匹配");
        return data;
    }
}
