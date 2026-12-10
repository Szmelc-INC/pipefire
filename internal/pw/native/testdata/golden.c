/* Generates testdata/golden.txt with libspa's own POD builder, so the Go
 * codec is checked against the reference encoder byte for byte.
 *
 *   cc $(pkg-config --cflags libspa-0.2) golden.c -o golden && ./golden > golden.txt
 */
#include <stdio.h>
#include <spa/pod/builder.h>
#include <spa/param/props.h>
#include <spa/param/route.h>
#include <spa/param/profile.h>
#include <spa/param/param.h>

static void dump(const char *name, struct spa_pod *p)
{
	const unsigned char *b = (const void *)p;
	printf("%s ", name);
	for (unsigned i = 0; i < SPA_POD_SIZE(p); i++)
		printf("%02x", b[i]);
	printf("\n");
}

int main(void)
{
	uint8_t buf[4096];
	struct spa_pod_builder b;
	struct spa_pod_frame f[2];
	struct spa_pod *p;
	float vols[2] = { 0.125f, 0.125f };
	uint32_t ids[3] = { 2, 8, 9 };

	b = SPA_POD_BUILDER_INIT(buf, sizeof(buf));
	p = spa_pod_builder_add_struct(&b,
		SPA_POD_Int(7), SPA_POD_String("hi"), SPA_POD_String(NULL),
		SPA_POD_Long(-2), SPA_POD_Id(3), SPA_POD_Bool(true),
		SPA_POD_Float(0.5f), SPA_POD_Double(1.25),
		SPA_POD_Fraction(&SPA_FRACTION(1, 48000)),
		SPA_POD_Rectangle(&SPA_RECTANGLE(640, 480)),
		SPA_POD_Bytes("abc", 3));
	dump("scalars", p);

	b = SPA_POD_BUILDER_INIT(buf, sizeof(buf));
	spa_pod_builder_push_object(&b, &f[0], SPA_TYPE_OBJECT_ParamRoute, SPA_PARAM_Route);
	spa_pod_builder_add(&b,
		SPA_PARAM_ROUTE_index, SPA_POD_Int(1),
		SPA_PARAM_ROUTE_device, SPA_POD_Int(2), 0);
	spa_pod_builder_prop(&b, SPA_PARAM_ROUTE_props, 0);
	spa_pod_builder_push_object(&b, &f[1], SPA_TYPE_OBJECT_Props, SPA_PARAM_Props);
	spa_pod_builder_add(&b,
		SPA_PROP_channelVolumes, SPA_POD_Array(sizeof(float), SPA_TYPE_Float, 2, vols),
		SPA_PROP_mute, SPA_POD_Bool(false), 0);
	spa_pod_builder_pop(&b, &f[1]);
	spa_pod_builder_add(&b, SPA_PARAM_ROUTE_save, SPA_POD_Bool(true), 0);
	p = spa_pod_builder_pop(&b, &f[0]);
	dump("route", p);

	b = SPA_POD_BUILDER_INIT(buf, sizeof(buf));
	p = spa_pod_builder_add_object(&b, SPA_TYPE_OBJECT_ParamProfile, SPA_PARAM_Profile,
		SPA_PARAM_PROFILE_index, SPA_POD_Int(4),
		SPA_PARAM_PROFILE_save, SPA_POD_Bool(true));
	dump("profile", p);

	b = SPA_POD_BUILDER_INIT(buf, sizeof(buf));
	spa_pod_builder_push_struct(&b, &f[0]);
	spa_pod_builder_int(&b, 1);
	spa_pod_builder_string(&b, "node.name");
	spa_pod_builder_string(&b, "x");
	p = spa_pod_builder_pop(&b, &f[0]);
	dump("dict", p);

	b = SPA_POD_BUILDER_INIT(buf, sizeof(buf));
	p = spa_pod_builder_add_struct(&b,
		SPA_POD_CHOICE_ENUM_Int(3, 44100, 44100, 48000),
		SPA_POD_Array(sizeof(uint32_t), SPA_TYPE_Id, 3, ids));
	dump("choice", p);
	return 0;
}
