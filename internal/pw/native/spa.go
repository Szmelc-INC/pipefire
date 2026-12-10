package native

// SPA ids PipeFire reads and writes. Values come from the libspa 1.6 headers
// (checked with a C program; see testdata/golden.c for the encoder check).
const (
	// Param ids (spa/param/param.h).
	ParamProps       uint32 = 2
	ParamEnumProfile uint32 = 8
	ParamProfile     uint32 = 9
	ParamEnumRoute   uint32 = 12
	ParamRoute       uint32 = 13

	// Param info flags.
	ParamInfoRead uint32 = 2

	// Object types (spa/utils/type.h).
	ObjProps        uint32 = 0x40002
	ObjParamProfile uint32 = 0x40007
	ObjParamRoute   uint32 = 0x40009

	// Props keys (spa/param/props.h).
	PropVolume         uint32 = 0x10003
	PropMute           uint32 = 0x10004
	PropChannelVolumes uint32 = 0x10008
	PropVolumeBase     uint32 = 0x10009
	PropVolumeStep     uint32 = 0x1000a
	PropChannelMap     uint32 = 0x1000b
	PropMonitorMute    uint32 = 0x1000c
	PropMonitorVolumes uint32 = 0x1000d
	PropSoftMute       uint32 = 0x1000f
	PropSoftVolumes    uint32 = 0x10010

	// Profile keys (spa/param/profile.h).
	ProfileIndex       uint32 = 1
	ProfileName        uint32 = 2
	ProfileDescription uint32 = 3
	ProfilePriority    uint32 = 4
	ProfileAvailable   uint32 = 5
	ProfileSave        uint32 = 8

	// Route keys (spa/param/route.h).
	RouteIndex       uint32 = 1
	RouteDirection   uint32 = 2
	RouteDevice      uint32 = 3
	RouteName        uint32 = 4
	RouteDescription uint32 = 5
	RoutePriority    uint32 = 6
	RouteAvailable   uint32 = 7
	RouteProps       uint32 = 10
	RouteSave        uint32 = 13
)

var paramNames = map[uint32]string{
	ParamProps:       "Props",
	ParamEnumProfile: "EnumProfile",
	ParamProfile:     "Profile",
	ParamEnumRoute:   "EnumRoute",
	ParamRoute:       "Route",
}

var propsKeys = map[uint32]string{
	PropVolume:         "volume",
	PropMute:           "mute",
	PropChannelVolumes: "channelVolumes",
	PropVolumeBase:     "volumeBase",
	PropVolumeStep:     "volumeStep",
	PropChannelMap:     "channelMap",
	PropMonitorMute:    "monitorMute",
	PropMonitorVolumes: "monitorVolumes",
	PropSoftMute:       "softMute",
	PropSoftVolumes:    "softVolumes",
}

var profileKeys = map[uint32]string{
	ProfileIndex:       "index",
	ProfileName:        "name",
	ProfileDescription: "description",
	ProfilePriority:    "priority",
	ProfileAvailable:   "available",
	ProfileSave:        "save",
}

var routeKeys = map[uint32]string{
	RouteIndex:       "index",
	RouteDirection:   "direction",
	RouteDevice:      "device",
	RouteName:        "name",
	RouteDescription: "description",
	RoutePriority:    "priority",
	RouteAvailable:   "available",
	RouteProps:       "props",
	RouteSave:        "save",
}

// availability names SPA_PARAM_AVAILABILITY_* like pw-dump.
var availability = []string{"unknown", "no", "yes"}

// audioChannels names SPA_AUDIO_CHANNEL_* positions (spa/param/audio/raw.h).
var audioChannels = []string{"UNK", "NA", "MONO", "FL", "FR", "FC", "LFE", "SL", "SR", "FLC", "FRC",
	"RC", "RL", "RR", "TC", "TFL", "TFC", "TFR", "TRL", "TRC", "TRR", "RLC", "RRC", "FLW", "FRW",
	"LFE2", "FLH", "FCH", "FRH", "TFLC", "TFRC", "TSL", "TSR", "LLFE", "RLFE", "BC", "BLC", "BRC"}

// ParamMap converts a param object into the JSON-like map pw-dump prints
// (key names from the SPA type info, enums as names, numbers as float64).
// Keys PipeFire does not know are left out.
func ParamMap(p Pod) map[string]any {
	o, ok := p.(Object)
	if !ok {
		return nil
	}
	var keys map[uint32]string
	switch o.ObjType {
	case ObjProps:
		keys = propsKeys
	case ObjParamProfile:
		keys = profileKeys
	case ObjParamRoute:
		keys = routeKeys
	default:
		return map[string]any{}
	}
	out := map[string]any{}
	for _, pr := range o.Props {
		name, ok := keys[pr.Key]
		if !ok {
			continue
		}
		switch {
		case (name == "available") && o.ObjType != ObjProps:
			if id, ok := pr.Value.(ID); ok && int(id) < len(availability) {
				out[name] = availability[id]
				continue
			}
		case name == "direction":
			if id, ok := pr.Value.(ID); ok {
				out[name] = map[uint32]string{0: "Input", 1: "Output"}[uint32(id)]
				continue
			}
		case name == "channelMap":
			if a, ok := pr.Value.(Array); ok {
				var names []any
				for _, it := range a.Items {
					if id, ok := it.(ID); ok && int(id) < len(audioChannels) {
						names = append(names, audioChannels[id])
					} else {
						names = append(names, jsonValue(it))
					}
				}
				out[name] = names
				continue
			}
		}
		out[name] = jsonValue(pr.Value)
	}
	return out
}

// jsonValue converts a POD into a JSON-like Go value.
func jsonValue(p Pod) any {
	switch v := p.(type) {
	case None:
		return nil
	case Bool:
		return bool(v)
	case ID:
		return float64(v)
	case Int:
		return float64(v)
	case Long:
		return float64(v)
	case Float:
		return dumpFloat(float64(v))
	case Double:
		return dumpFloat(float64(v))
	case String:
		return string(v)
	case Array:
		out := make([]any, 0, len(v.Items))
		for _, it := range v.Items {
			out = append(out, jsonValue(it))
		}
		return out
	case Struct:
		out := make([]any, 0, len(v))
		for _, it := range v {
			out = append(out, jsonValue(it))
		}
		return out
	case Choice:
		if len(v.Values) > 0 {
			return jsonValue(v.Values[0])
		}
		return nil
	case Object:
		return ParamMap(v)
	}
	return nil
}
