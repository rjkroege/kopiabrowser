// prompts/124 B1: an ad-hoc-signed (not our team) client of the writer's
// Mach service. The writer's peer code-signing requirement must refuse it.
import Foundation
import XPC

let conn = xpc_connection_create_mach_service("L3UL39T9CD.org.liqui.kopiabrowser.writer", nil, 0)
xpc_connection_set_event_handler(conn) { ev in print("event:", String(cString: xpc_copy_description(ev))) }
xpc_connection_resume(conn)
let msg = xpc_dictionary_create(nil, nil, 0)
xpc_dictionary_set_string(msg, "json", "{\"op\":\"ping\",\"from\":\"badpeer\"}")
let reply = xpc_connection_send_message_with_reply_sync(conn, msg)
if xpc_get_type(reply) == XPC_TYPE_ERROR {
    print("refused:", String(cString: xpc_copy_description(reply)))
    exit(0)
}
print("ACCEPTED (bad):", xpc_dictionary_get_string(reply, "json").map { String(cString: $0) } ?? "")
exit(1)
