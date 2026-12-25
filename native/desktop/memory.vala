// GTK/GIO workers otherwise reserve many independent heaps on glibc systems with huge pages.
#if GLIBC
[CCode (cname = "mallopt", cheader_filename = "malloc.h")]
private extern int mallopt (int option, int value);
[CCode (cname = "M_ARENA_MAX", cheader_filename = "malloc.h")]
private extern const int ARENA_MAX;
#endif
internal void compact_heaps () {
#if GLIBC
    if (Environment.get_variable ("MALLOC_ARENA_MAX") == null) mallopt (ARENA_MAX, 2);
#endif
}
