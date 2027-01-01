# bot-deploy가 띄우는 버전에 한국어 형태소 분석을 더한 테스트용 이미지. 쓰지 않는 플러그인은 빨리 뜨게 지움
FROM opensearchproject/opensearch:3.10.1@sha256:e4376b22e50c281676aba06a35eefcb28c6481d956ac751c71f2a4551eb4a108
RUN rm -rf plugins/* && bin/opensearch-plugin install --batch analysis-nori
