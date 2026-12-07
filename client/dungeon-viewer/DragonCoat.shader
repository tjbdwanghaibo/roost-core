Shader "Dungeon/AuthorCoat" {
 Properties { _MainTex ("Author color (A = smoothness)", 2D) = "white" {} _BumpMap ("Author normal",2D)="bump"{} }
 SubShader {
  Tags { "RenderType"="Opaque" } Cull Off
  CGPROGRAM
  #pragma surface surf Standard fullforwardshadows
  #pragma target 3.0
  sampler2D _MainTex,_BumpMap;
  struct Input { float2 uv_MainTex; float facing : VFACE; };
  void surf(Input IN,inout SurfaceOutputStandard o){fixed4 c=tex2D(_MainTex,IN.uv_MainTex);o.Albedo=c.rgb;o.Smoothness=c.a;o.Metallic=0;o.Normal=UnpackNormal(tex2D(_BumpMap,IN.uv_MainTex));if(IN.facing<0)o.Normal.z=-o.Normal.z;o.Alpha=1;}
  ENDCG
 }
 FallBack "Diffuse"
}
